package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
	"gopkg.in/yaml.v3"
)

// CheckResult is what validation reports back to the editor.
type CheckResult struct {
	OK       bool     `json:"ok"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
	// Overridden lists the keys that differ from what Honeycomb generates.
	Overridden []string `json:"overridden"`
	// Output is the service's own config checker output, when it ran.
	Output string `json:"output,omitempty"`
}

// Validate checks an edited config without applying it: YAML syntax,
// Honeycomb's own guard rails, then the service's own config checker.
func (m *Manager) Validate(ctx context.Context, svc string, content []byte) CheckResult {
	s := m.settings.Get()
	return m.check(ctx, svc, s, content)
}

func (m *Manager) check(ctx context.Context, svc string, s settings.Settings, content []byte) CheckResult {
	res := CheckResult{Errors: []string{}, Warnings: []string{}, Overridden: []string{}}
	tree, err := yamlx.Parse(content)
	if err != nil {
		res.Errors = append(res.Errors, "YAML: "+yamlError(err))
		return res
	}
	base, err := m.Base(svc, s)
	if err != nil {
		res.Errors = append(res.Errors, err.Error())
		return res
	}
	res.Overridden = yamlx.Diff(base, tree).Paths()
	if res.Overridden == nil {
		res.Overridden = []string{}
	}
	if _, ok := bridgeID(svc); ok {
		guardBridge(svc, s, base, tree, &res)
		if len(res.Errors) == 0 {
			// Bridges have no offline config checker; a bad value shows up
			// as a failed start, which rolls back.
			res.OK = true
		}
		return res
	}
	if svc == SygnalService {
		guardSygnal(s, base, tree, &res)
		// Sygnal has no offline checker; a bad value fails its health
		// check and rolls back.
		res.OK = len(res.Errors) == 0
		return res
	}
	if svc == LiveKitService {
		guardLiveKit(base, tree, &res)
		// LiveKit has no offline checker; a bad value fails its health
		// check and rolls back.
		res.OK = len(res.Errors) == 0
		return res
	}
	if svc == MASService {
		guardMAS(base, tree, &res)
		if len(res.Errors) > 0 {
			return res
		}
		out, err := m.runMASCheck(ctx, s, content)
		res.Output = out
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			return res
		}
		res.OK = true
		return res
	}
	guardSynapse(s, tree, &res)
	if !yamlx.Equal(tree["matrix_authentication_service"], base["matrix_authentication_service"]) {
		res.Errors = append(res.Errors, "matrix_authentication_service must stay as Honeycomb sets it; it's how Synapse hands sign-in to MAS.")
	}
	if !yamlx.Equal(tree["app_service_config_files"], base["app_service_config_files"]) {
		res.Warnings = append(res.Warnings, "app_service_config_files is managed on the Bridges and Calls pages, so your edit to it will be replaced.")
	}
	if rtc, ok := base["matrix_rtc"]; ok && !yamlx.Equal(tree["matrix_rtc"], rtc) {
		res.Warnings = append(res.Warnings, "matrix_rtc is how apps find the call server. If it doesn't match the Calls page, calls stop working.")
	}
	if len(res.Errors) > 0 {
		return res
	}
	// The registrations must exist for Synapse's checker to load them.
	if err := m.writeRegistrations(s); err != nil {
		res.Errors = append(res.Errors, err.Error())
		return res
	}
	out, err := m.runSynapseCheck(ctx, s, content)
	res.Output = out
	if err != nil {
		res.Errors = append(res.Errors, err.Error())
		return res
	}
	res.OK = true
	return res
}

// guardSynapse blocks edits that would break the instance in ways a restart
// can't fix, and warns about risky ones.
func guardSynapse(s settings.Settings, tree map[string]any, res *CheckResult) {
	if sn, _ := tree["server_name"].(string); sn != s.ServerName {
		res.Errors = append(res.Errors, fmt.Sprintf("server_name must stay %q. It's part of every user ID and room, so changing it breaks the server.", s.ServerName))
	}
	if p, _ := tree["signing_key_path"].(string); p != render.SynapseSigningKey {
		res.Errors = append(res.Errors, "signing_key_path must stay "+render.SynapseSigningKey+". Other servers trust this key; losing it breaks federation.")
	}
	if db, ok := tree["database"].(map[string]any); ok {
		if name, _ := db["name"].(string); name != "psycopg2" {
			res.Warnings = append(res.Warnings, "The database isn't Honeycomb's PostgreSQL any more. Backups and migrations won't cover it.")
		}
	} else {
		res.Errors = append(res.Errors, "database is missing; Synapse would fall back to SQLite and lose access to your data.")
	}
	listeners, _ := tree["listeners"].([]any)
	found := false
	for _, l := range listeners {
		if lm, ok := l.(map[string]any); ok && yamlx.Equal(lm["port"], render.SynapsePort) {
			found = true
		}
	}
	if !found {
		res.Errors = append(res.Errors, fmt.Sprintf("keep a listener on port %d; the health check and your reverse proxy use it.", render.SynapsePort))
	}
	if reg, _ := tree["enable_registration"].(bool); reg {
		if tok, _ := tree["registration_requires_token"].(bool); !tok {
			res.Warnings = append(res.Warnings, "Anyone can sign up without an invite token. Public servers with open sign-up get spam accounts quickly.")
		}
	}
}

// guardBridge blocks edits that would disconnect a bridge from Synapse or
// Honeycomb, or rename every bridged contact.
func guardBridge(svc string, s settings.Settings, base, tree map[string]any, res *CheckResult) {
	b, _, err := bridgeOf(svc, s)
	if err != nil {
		res.Errors = append(res.Errors, err.Error())
		return
	}
	errs, warns := bridges.Guard(s, b, tree)
	res.Errors = append(res.Errors, errs...)
	res.Warnings = append(res.Warnings, warns...)
	path, baseTmpl := bridges.UsernameTemplate(base)
	if _, tmpl := bridges.UsernameTemplate(tree); tmpl != baseTmpl {
		res.Errors = append(res.Errors, path+" must stay as it is. Changing it renames every bridged contact and breaks existing chats.")
	}
	if bridges.BotUsername(base) != bridges.BotUsername(tree) {
		res.Errors = append(res.Errors, "the bridge bot's username must stay as it is; Synapse's registration for this bridge uses it.")
	}
}

func yamlError(err error) string {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "yaml: ")
	return msg
}

// runSynapseCheck loads the candidate config with Synapse's own parser in a
// throwaway container, so typos in values are caught before a restart.
func (m *Manager) runSynapseCheck(ctx context.Context, s settings.Settings, content []byte) (string, error) {
	dir := m.paths.local("synapse")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	name := ".candidate-" + settings.RandomString(6) + ".yaml"
	if err := settings.WriteFileAtomic(filepath.Join(dir, name), content, 0o644); err != nil {
		return "", err
	}
	defer os.Remove(filepath.Join(dir, name))
	if err := m.ensureImage(ctx, s.Synapse.Image, func(string, ...any) {}); err != nil {
		return "", err
	}
	id, err := m.docker.Create(ctx, docker.ContainerSpec{
		Image:      s.Synapse.Image,
		Entrypoint: []string{"python", "-m", "synapse.config"},
		Cmd:        []string{"-c", "/data/" + name},
		Binds:      []string{m.paths.host("synapse") + ":/data"},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "synapse-check"},
		Restart:    "no",
	})
	if err != nil {
		return "", err
	}
	defer m.docker.Remove(context.WithoutCancel(ctx), id)
	if err := m.docker.Start(ctx, id); err != nil {
		return "", err
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	code, err := m.docker.Wait(waitCtx, id)
	if err != nil {
		return "", err
	}
	out, _ := m.docker.Logs(ctx, id, 200)
	out = stripTimestamps(out)
	if code != 0 || !strings.Contains(out, "Config parses OK") {
		if strings.TrimSpace(out) == "" {
			return out, fmt.Errorf("Synapse's config check exited with code %d and printed nothing", code)
		}
		return out, errors.New("Synapse rejected this config: " + lastErrorLine(out))
	}
	return out, nil
}

func stripTimestamps(logs string) string {
	lines := strings.Split(strings.TrimRight(logs, "\n"), "\n")
	for i, l := range lines {
		if len(l) > 30 && l[4] == '-' && l[10] == 'T' {
			if sp := strings.IndexByte(l, ' '); sp > 0 {
				lines[i] = l[sp+1:]
			}
		}
	}
	return strings.Join(lines, "\n")
}

func lastErrorLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return "see the output below"
}

// --- Apply, history and rollback -----------------------------------------

// Snapshot is one saved version of a service's config.
type Snapshot struct {
	ID     string    `json:"id"`
	Time   time.Time `json:"time"`
	Reason string    `json:"reason"`
}

type snapshotMeta struct {
	Time     time.Time `yaml:"time"`
	Reason   string    `yaml:"reason"`
	Settings []byte    `yaml:"settings,omitempty"`
}

func (m *Manager) historyDir(svc string) string { return m.paths.local("history", svc) }

// saveSnapshot records the config that is live now, before a change.
func (m *Manager) saveSnapshot(svc, reason string) (string, error) {
	cur, err := os.ReadFile(m.configPath(svc))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	id := time.Now().UTC().Format("20060102T150405.000Z")
	dir := filepath.Join(m.historyDir(svc), id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := settings.WriteFileAtomic(filepath.Join(dir, "config.yaml"), cur, 0o600); err != nil {
		return "", err
	}
	if o, err := os.ReadFile(m.overridesPath(svc)); err == nil {
		if err := settings.WriteFileAtomic(filepath.Join(dir, "overrides.yaml"), o, 0o600); err != nil {
			return "", err
		}
	}
	st, _ := os.ReadFile(m.paths.local("honeycomb.yaml"))
	meta, _ := yaml.Marshal(snapshotMeta{Time: time.Now().UTC(), Reason: reason, Settings: st})
	if err := settings.WriteFileAtomic(filepath.Join(dir, "meta.yaml"), meta, 0o600); err != nil {
		return "", err
	}
	m.pruneHistory(svc, 50)
	return id, nil
}

func (m *Manager) pruneHistory(svc string, keep int) {
	entries, err := os.ReadDir(m.historyDir(svc))
	if err != nil || len(entries) <= keep {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, n := range names[:len(names)-keep] {
		os.RemoveAll(filepath.Join(m.historyDir(svc), n))
	}
}

// History lists saved versions, newest first.
func (m *Manager) History(svc string) ([]Snapshot, error) {
	entries, err := os.ReadDir(m.historyDir(svc))
	if errors.Is(err, os.ErrNotExist) {
		return []Snapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Snapshot{}
	for _, e := range entries {
		var meta snapshotMeta
		data, err := os.ReadFile(filepath.Join(m.historyDir(svc), e.Name(), "meta.yaml"))
		if err != nil || yaml.Unmarshal(data, &meta) != nil {
			continue
		}
		out = append(out, Snapshot{ID: e.Name(), Time: meta.Time, Reason: meta.Reason})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// SnapshotConfig returns the config saved in a snapshot.
func (m *Manager) SnapshotConfig(svc, id string) ([]byte, error) {
	if strings.ContainsAny(id, `/\`) || strings.HasPrefix(id, ".") {
		return nil, errors.New("bad snapshot id")
	}
	return os.ReadFile(filepath.Join(m.historyDir(svc), id, "config.yaml"))
}

// Apply validates and applies an edited config for svc. If the service
// doesn't come back healthy, the previous config is restored.
func (m *Manager) Apply(ctx context.Context, svc string, content []byte, reason string, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	return m.apply(ctx, svc, s, nil, content, reason, log)
}

// ApplySettings saves new simple settings and regenerates the config from
// them, keeping the user's overrides. Settings are restored on failure.
func (m *Manager) ApplySettings(ctx context.Context, next settings.Settings, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := next.Validate(); err != nil {
		return err
	}
	prev := m.settings.Get()
	if next.ServerName != prev.ServerName && prev.SetupComplete {
		return errors.New("the server name can't change after setup")
	}
	cfg, _, err := m.Effective("synapse", next)
	if err != nil {
		return err
	}
	if err := m.apply(ctx, "synapse", next, &prev, cfg, "Settings changed", log); err != nil {
		return err
	}
	if err := m.republish(ctx, next, log); err != nil {
		log("Opening or closing the ports failed: %v", err)
		log("Putting the previous settings back")
		cfg, _, rerr := m.Effective("synapse", prev)
		if rerr == nil {
			rerr = m.apply(ctx, "synapse", prev, &next, cfg, "Settings put back", log)
		}
		if rerr == nil {
			rerr = m.republish(ctx, prev, log)
		}
		if rerr != nil {
			return fmt.Errorf("%w; putting the settings back also failed: %v", err, rerr)
		}
		return fmt.Errorf("rolled back: %w", err)
	}
	// MAS follows the sign-up settings.
	if next.Auth.Enabled {
		masCfg, _, err := m.Effective(MASService, next)
		if err != nil {
			return err
		}
		if cur, _ := os.ReadFile(m.configPath(MASService)); string(cur) != string(masCfg) {
			if err := m.apply(ctx, MASService, next, nil, masCfg, "Settings changed", log); err != nil {
				return err
			}
		}
	}
	m.refreshSwarm(ctx, next, log)
	// Bridges read the server settings too (admin user, permissions).
	return m.refreshBridges(ctx, next, log)
}

// republish recreates the running services whose ports on this machine follow
// the proxy settings, other than Synapse. The ones that already match stay up.
func (m *Manager) republish(ctx context.Context, s settings.Settings, log func(string, ...any)) error {
	var svcs []string
	if s.Auth.Enabled {
		svcs = append(svcs, MASService)
	}
	if s.Push.Enabled {
		svcs = append(svcs, SygnalService)
	}
	if s.Calls.Enabled {
		svcs = append(svcs, LiveKitService)
	}
	for _, svc := range svcs {
		cfg, err := os.ReadFile(m.configPath(svc))
		if err != nil {
			return err
		}
		if err := m.settle(ctx, m.spec(svc, s, hashBytes(cfg)), log); err != nil {
			return m.withLogs(ctx, svc, err)
		}
	}
	if s.Calls.Enabled {
		return m.settle(ctx, m.callsAuthSpec(s), log)
	}
	return nil
}

// settle makes a container match its spec and waits for it if that took a
// restart.
func (m *Manager) settle(ctx context.Context, spec docker.ContainerSpec, log func(string, ...any)) error {
	changed, err := m.ensureContainer(ctx, spec, log)
	if err != nil {
		return fmt.Errorf("%s: %w", spec.Name, err)
	}
	if !changed {
		return nil
	}
	return m.waitHealthy(ctx, spec.Name, log)
}

// apply does the work for Apply and ApplySettings. When prev is set, the
// settings file is part of the change and is restored on rollback.
func (m *Manager) apply(ctx context.Context, svc string, s settings.Settings, prev *settings.Settings, content []byte, reason string, log func(string, ...any)) error {
	if _, err := m.Base(svc, s); err != nil {
		return err
	}
	if id, ok := bridgeID(svc); ok {
		if b, _ := s.Bridge(id); !b.Enabled {
			return fmt.Errorf("turn %s on before changing its config", id)
		}
	}
	log("Checking the new configuration")
	res := m.check(ctx, svc, s, content)
	for _, w := range res.Warnings {
		log("Warning: %s", w)
	}
	if !res.OK {
		return fmt.Errorf("the configuration isn't valid: %s", strings.Join(res.Errors, "; "))
	}
	base, _ := m.Base(svc, s)
	tree, _ := yamlx.Parse(content)
	if svc == "synapse" {
		// Bridges own this list; it always follows the enabled bridges.
		if files, ok := base["app_service_config_files"]; ok {
			tree["app_service_config_files"] = files
		} else {
			delete(tree, "app_service_config_files")
		}
	}
	overrides := yamlx.Diff(base, tree)

	prevConfig, _ := os.ReadFile(m.configPath(svc))
	prevOverrides, _ := m.Overrides(svc)
	if _, err := m.saveSnapshot(svc, reason); err != nil {
		return fmt.Errorf("saving a backup of the current config: %w", err)
	}

	// Write the normalised effective config, so the file on disk always
	// matches generated + overrides exactly.
	normalised, err := yamlx.Marshal(overrides.Apply(base))
	if err != nil {
		return err
	}
	normalised = append([]byte(header(svc)), normalised...)

	if prev != nil {
		if _, err := m.settings.Update(func(cur *settings.Settings) error { *cur = s; return nil }); err != nil {
			return err
		}
	}
	if err := m.writeOverrides(svc, overrides); err != nil {
		return err
	}
	if err := m.writeFiles(svc, s, normalised); err != nil {
		return err
	}
	if svc == MASService {
		if err := m.syncMAS(ctx, s, log); err != nil {
			log("Warning: %v", err)
		}
	}
	log("Restarting %s", svc)
	_, err = m.ensureContainer(ctx, m.spec(svc, s, hashBytes(normalised)), log)
	if err == nil {
		err = m.waitHealthy(ctx, containerName(svc), log)
	}
	if err == nil {
		log("Applied. %s is running with the new configuration.", svc)
		return nil
	}
	failure := m.withLogs(ctx, svc, err)
	log("The new configuration failed: %v", err)
	if len(prevConfig) == 0 {
		return failure
	}

	log("Rolling back to the previous configuration")
	restoreSettings := m.settings.Get()
	if prev != nil {
		restoreSettings = *prev
		if _, rerr := m.settings.Update(func(cur *settings.Settings) error { *cur = *prev; return nil }); rerr != nil {
			return fmt.Errorf("%w; restoring settings also failed: %v", failure, rerr)
		}
	}
	if rerr := m.writeOverrides(svc, prevOverrides); rerr != nil {
		return fmt.Errorf("%w; rollback failed: %v", failure, rerr)
	}
	if rerr := m.writeFiles(svc, restoreSettings, prevConfig); rerr != nil {
		return fmt.Errorf("%w; rollback failed: %v", failure, rerr)
	}
	if svc == MASService {
		_ = m.syncMAS(ctx, restoreSettings, log)
	}
	if _, rerr := m.ensureContainer(ctx, m.spec(svc, restoreSettings, hashBytes(prevConfig)), log); rerr != nil {
		return fmt.Errorf("%w; rollback failed: %v", failure, rerr)
	}
	if rerr := m.waitHealthy(ctx, containerName(svc), log); rerr != nil {
		return fmt.Errorf("%w; after rolling back, %s still isn't healthy: %v", failure, svc, rerr)
	}
	log("Rolled back. %s is running with the previous configuration.", svc)
	return fmt.Errorf("rolled back: %w", failure)
}

// Revert re-applies a saved snapshot, including the settings at that time.
func (m *Manager) Revert(ctx context.Context, svc, id string, log func(string, ...any)) error {
	cfg, err := m.SnapshotConfig(svc, id)
	if err != nil {
		return fmt.Errorf("reading snapshot %s: %w", id, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	var prev *settings.Settings
	if data, err := os.ReadFile(filepath.Join(m.historyDir(svc), id, "meta.yaml")); err == nil {
		var meta snapshotMeta
		if yaml.Unmarshal(data, &meta) == nil && len(meta.Settings) > 0 {
			old := s
			if yaml.Unmarshal(meta.Settings, &old) == nil {
				// Secrets and the admin login always stay current.
				old.Secrets, old.Admin, old.SetupComplete = s.Secrets, s.Admin, s.SetupComplete
				// Bridges are added and removed on their own page, not by
				// restoring an old config.
				old.Bridges, old.DoublePuppet = s.Bridges, s.DoublePuppet
				// Sign-in providers only come back with MAS's own history;
				// MAS can't be turned off by restoring an old config.
				if svc != MASService {
					old.Auth = s.Auth
				}
				old.Auth.Enabled, old.Auth.Secrets = s.Auth.Enabled, s.Auth.Secrets
				old.Push, old.Alerts, old.Recovery = s.Push, s.Alerts, s.Recovery
				// Calls keep their address and keys; LiveKit's own history
				// only brings back its config.
				old.Calls = s.Calls
				old.AI, old.Swarm, old.Tools = s.AI, s.Swarm, s.Tools
				cur := s
				prev, s = &cur, old
			}
		}
	}
	return m.apply(ctx, svc, s, prev, cfg, "Reverted to "+id, log)
}

// --- Status ------------------------------------------------------------------

// ServiceStatus is one row on the dashboard.
type ServiceStatus struct {
	Service
	Exists    bool   `json:"exists"`
	State     string `json:"state"`
	Health    string `json:"health"`
	Image     string `json:"image"`
	StartedAt string `json:"startedAt"`
}

func (m *Manager) Status(ctx context.Context) []ServiceStatus {
	all := AllServices(m.settings.Get())
	out := make([]ServiceStatus, 0, len(all))
	for _, svc := range all {
		st := ServiceStatus{Service: svc, State: "not installed"}
		if info, err := m.docker.Inspect(ctx, containerName(svc.Name)); err == nil {
			st.Exists = true
			st.State = info.State.Status
			st.Health = info.HealthStatus()
			if u := m.probeURL(containerName(svc.Name)); u != "" && info.State.Running {
				st.Health = "healthy"
				if probe(ctx, u) != nil {
					st.Health = "unhealthy"
				}
			}
			st.Image = info.Config.Image
			st.StartedAt = info.State.StartedAt
		} else if !errors.Is(err, docker.ErrNotFound) {
			st.State = "unknown: " + err.Error()
		}
		out = append(out, st)
	}
	return out
}

// Known reports whether svc is a core service or an existing bridge.
func (m *Manager) Known(svc string) bool {
	for _, s := range AllServices(m.settings.Get()) {
		if s.Name == svc {
			return true
		}
	}
	return false
}

func (m *Manager) Logs(ctx context.Context, svc string, tail int) (string, error) {
	if !m.Known(svc) {
		return "", fmt.Errorf("unknown service %q", svc)
	}
	return m.docker.Logs(ctx, containerName(svc), tail)
}

func (m *Manager) Restart(ctx context.Context, svc string, log func(string, ...any)) error {
	if !m.Known(svc) {
		return fmt.Errorf("unknown service %q", svc)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	log("Restarting %s", svc)
	if err := m.docker.Restart(ctx, containerName(svc)); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, containerName(svc), log); err != nil {
		return m.withLogs(ctx, svc, err)
	}
	return nil
}
