package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
)

// SwarmService is the assistant. It's configured from the Swarm page only
// (it reads environment variables).
const SwarmService = "swarm"

func (m *Manager) swarmSpec(s settings.Settings) docker.ContainerSpec {
	return docker.ContainerSpec{
		Name:    containerName(SwarmService),
		Image:   s.Swarm.Image,
		Network: Network,
		Aliases: []string{render.SwarmContainer},
		Labels:  map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: SwarmService},
		Env:     render.SwarmEnv(s, os.Getenv("TZ")),
		Binds:   []string{m.paths.host("swarm") + ":/data"},
		// It acts on what a model says, so it gets as little as it can start
		// with: enough to hand its folder to the service user and become it.
		Limits: &docker.Limits{CapAdd: []string{"CHOWN", "DAC_OVERRIDE", "SETGID", "SETUID"}, Memory: 1 << 30},
		// The image has its own health check.
	}
}

// SwarmStatus is what the Swarm page shows.
type SwarmStatus struct {
	settings.Swarm
	BotID string `json:"botId"`
	// Used is whether it has been on, so the name can't change any more.
	Used   bool   `json:"used"`
	State  string `json:"state"`
	Health string `json:"health"`
	// Chip is whether this machine's security chip keeps what opens people's
	// assistants after it was off, and ChipProblem why not.
	Chip        bool   `json:"chip"`
	ChipProblem string `json:"chipProblem,omitempty"`
}

func (m *Manager) Swarm(ctx context.Context) SwarmStatus {
	s := m.settings.Get()
	st := SwarmStatus{Swarm: s.Swarm, BotID: s.SwarmBotID(), Used: s.Swarm.Used(), State: "off"}
	if s.Swarm.Enabled {
		st.State = "not running"
		st.Chip, st.ChipProblem = m.Keys.Chip()
		if info, err := m.docker.Inspect(ctx, containerName(SwarmService)); err == nil {
			st.State, st.Health = info.State.Status, info.HealthStatus()
		}
	}
	return st
}

func (m *Manager) startSwarm(ctx context.Context, s settings.Settings, log func(string, ...any)) error {
	if err := os.MkdirAll(m.paths.local("swarm"), 0o700); err != nil {
		return err
	}
	spec := m.swarmSpec(s)
	m.beforeSwarm(ctx, spec)
	if _, err := m.ensureContainer(ctx, spec, log); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, containerName(SwarmService), log); err != nil {
		return m.withLogs(ctx, SwarmService, err)
	}
	return nil
}

// refreshSwarm follows a change to the server's own settings. One that fails
// is reported but doesn't undo the change.
func (m *Manager) refreshSwarm(ctx context.Context, s settings.Settings, log func(string, ...any)) {
	if !s.Swarm.Enabled {
		return
	}
	if err := m.startSwarm(ctx, s, log); err != nil {
		log("Warning: Swarm: %v", err)
	}
}

// ApplySwarm saves the Swarm page and any image next has: it turns the
// assistant on or off, or restarts it with what changed.
func (m *Manager) ApplySwarm(ctx context.Context, next settings.Swarm, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	if !prev.SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	s := prev
	w := &s.Swarm
	w.Enabled, w.HomeNetwork = next.Enabled, next.HomeNetwork
	if next.Image != "" {
		w.Image = next.Image
	}
	if name := strings.TrimSpace(next.Bot); name != "" && name != w.Bot {
		if w.Used() {
			return fmt.Errorf("the assistant's name stays %s, because people's chats are with that account", w.Bot)
		}
		w.Bot = name
	}
	if err := s.Validate(); err != nil {
		return err
	}
	if !w.Enabled && !prev.Swarm.Enabled {
		_, err := m.settings.Update(func(cur *settings.Settings) error { cur.Swarm = s.Swarm; return nil })
		log("Saved")
		return err
	}
	if !w.Enabled {
		cfg, _, err := m.Effective("synapse", s)
		if err != nil {
			return err
		}
		if err := m.apply(ctx, "synapse", s, &prev, cfg, "Swarm turned off", log); err != nil {
			return err
		}
		m.removeContainer(ctx, SwarmService, log)
		log("Swarm is off. People's chats, tasks and connections are kept for when it's turned on again.")
		return nil
	}

	if prev.Swarm.Enabled {
		err := m.startSwarm(ctx, s, log)
		if err == nil && render.SwarmSender(s) != render.SwarmSender(prev) {
			// The new version signs in to Synapse differently.
			var cfg []byte
			if cfg, _, err = m.Effective("synapse", s); err == nil {
				err = m.apply(ctx, "synapse", s, &prev, cfg, "Swarm updated", log)
			}
		}
		if err != nil {
			log("Swarm didn't start; going back to how it was")
			if berr := m.startSwarm(ctx, prev, log); berr != nil {
				return fmt.Errorf("%w; going back also failed: %v", err, berr)
			}
			return fmt.Errorf("rolled back: %w", err)
		}
		_, err = m.settings.Update(func(cur *settings.Settings) error { cur.Swarm = s.Swarm; return nil })
		log("Saved")
		return err
	}

	if !w.Used() {
		if err := m.nameFree(ctx, s.SwarmBotID()); err != nil {
			return err
		}
		w.Secrets = settings.NewSwarmSecrets()
	}
	if err := m.ConnectSelf(ctx); err != nil {
		log("Warning: Honeycomb couldn't join the %s network (%v), so it can't open Swarm's page", Network, err)
	}
	if err := m.startSwarm(ctx, s, log); err != nil {
		m.removeContainer(ctx, SwarmService, log)
		return err
	}
	cfg, _, err := m.Effective("synapse", s)
	if err == nil {
		err = m.apply(ctx, "synapse", s, &prev, cfg, "Swarm turned on", log)
	}
	if err != nil {
		m.removeContainer(ctx, SwarmService, log)
		return err
	}
	log("Swarm is on. People can write to %s, or open their page from My account to add a model first.", s.SwarmBotID())
	return nil
}

// nameFree makes sure the assistant doesn't take over somebody's account.
func (m *Manager) nameFree(ctx context.Context, id string) error {
	tok, err := m.adminToken(ctx)
	if err != nil {
		return err
	}
	var out struct {
		AppserviceID string `json:"appservice_id"`
	}
	err = synapseCall(ctx, http.MethodGet, "/_synapse/admin/v2/users/"+url.PathEscape(id), tok, nil, &out)
	var se *synapseError
	switch {
	case errors.As(err, &se) && se.Status == http.StatusNotFound:
		return nil
	case err != nil:
		return err
	case out.AppserviceID == render.SwarmAppserviceID:
		return nil
	}
	return fmt.Errorf("%s is somebody's account already; give the assistant another name", id)
}

// --- What Honeycomb asks Swarm ---------------------------------------------------

var (
	swarmURL    = render.SwarmURL()
	swarmClient = &http.Client{Timeout: 30 * time.Second}
)

// ErrSwarmOff is returned while the assistant is turned off.
var ErrSwarmOff = errors.New("the assistant isn't turned on")

// ErrOldSwarm is returned by a Swarm from before it could do what's asked.
var ErrOldSwarm = errors.New("this version of Swarm can't do that")

func (m *Manager) swarmCall(ctx context.Context, what, user string, out any) error {
	return m.swarmAsk(ctx, what, map[string]string{"user": user}, out)
}

func (m *Manager) swarmAsk(ctx context.Context, what string, ask map[string]string, out any) error {
	s := m.settings.Get()
	if !s.Swarm.Enabled {
		return ErrSwarmOff
	}
	body, _ := json.Marshal(ask)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, swarmURL+"/internal/"+what, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.Swarm.Secrets.Admin)
	req.Header.Set("Content-Type", "application/json")
	resp, err := swarmClient.Do(req)
	if err != nil {
		return errors.New("Swarm isn't answering. Check it on the Dashboard")
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusNotFound {
		return ErrOldSwarm
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Swarm answered with HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// SwarmApp is one of a person's apps, which wants their work done by Swarm
// here. Open is what opens their assistant if it's locked, made from a key only
// their apps have.
type SwarmApp struct{ ID, Name, Ticket, Open string }

// SwarmLink links user's app with their assistant, and gives Swarm's answer.
func (m *Manager) SwarmLink(ctx context.Context, user string, app SwarmApp) (json.RawMessage, error) {
	ask := map[string]string{"user": user}
	for name, value := range map[string]string{"id": app.ID, "name": app.Name, "ticket": app.Ticket, "open": app.Open} {
		if value != "" {
			ask[name] = value
		}
	}
	var out json.RawMessage
	err := m.swarmAsk(ctx, "link", ask, &out)
	return out, err
}

// SwarmTicket makes a link that opens user's page once.
func (m *Manager) SwarmTicket(ctx context.Context, user string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	err := m.swarmCall(ctx, "ticket", user, &out)
	return out.URL, err
}

// SwarmSignOut ends user's sessions on the page. Their tasks carry on.
func (m *Manager) SwarmSignOut(ctx context.Context, user string) error {
	if err := m.swarmCall(ctx, "signout", user, nil); !errors.Is(err, ErrSwarmOff) {
		return err
	}
	return nil
}

// SwarmEnd stops everything the assistant does for user, whose account is closed.
func (m *Manager) SwarmEnd(ctx context.Context, user string) error {
	if err := m.swarmCall(ctx, "end", user, nil); !errors.Is(err, ErrSwarmOff) {
		return err
	}
	return nil
}

// --- Backups -----------------------------------------------------------------------

func (m *Manager) swarmCopy() string { return m.paths.local("swarm-copy") }

// copySwarm sets aside what Swarm has saved, for a backup to pack while it
// goes on working. It reports whether there's anything.
func (m *Manager) copySwarm() (bool, error) {
	from, to := m.paths.local("swarm"), m.swarmCopy()
	if err := os.RemoveAll(to); err != nil {
		return false, err
	}
	if _, err := os.Stat(from); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return true, filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path != from {
			return nil // it was deleted or replaced just now
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		if !d.Type().IsRegular() || strings.HasSuffix(rel, ".tmp") || rel == "lock" {
			return nil
		}
		if err := copyFile(path, filepath.Join(to, rel)); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

// copyFile really copies: files that are changed in place, such as the
// databases for checking devices, would go on changing behind a link.
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
