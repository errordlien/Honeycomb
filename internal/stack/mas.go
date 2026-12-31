package stack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// MASService is the service name of Matrix Authentication Service.
const MASService = "mas"

func (m *Manager) masDir() string { return m.paths.local("mas") }

func masUser(s settings.Settings) string { return fmt.Sprintf("%d:%d", s.Host.UID, s.Host.GID) }

func (m *Manager) writeMASFiles(s settings.Settings, config []byte) error {
	dir := m.masDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(filepath.Join(dir, "config.yaml"), config, 0o600); err != nil {
		return err
	}
	return chownTree(dir, s.Host.UID, s.Host.GID)
}

func (m *Manager) masSpec(s settings.Settings, configHash string) docker.ContainerSpec {
	ports := map[int]int{}
	if p := s.Proxy.Publish(s.Auth.HostPort); p > 0 {
		ports[p] = render.MASPort
	}
	return docker.ContainerSpec{
		Name:    containerName(MASService),
		Image:   s.Auth.Image,
		Network: Network,
		Aliases: []string{render.MASContainer},
		Labels:  map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: MASService},
		Cmd:     []string{"server", "-c", render.MASConfigPath},
		User:    masUser(s),
		Env:     []string{"HONEYCOMB_CONFIG_HASH=" + configHash},
		Binds:   []string{m.paths.host("mas") + ":/data"},
		Ports:   ports,
		// The image has no shell or HTTP client for a Docker health check;
		// Honeycomb polls MAS's health listener itself (see probeURL).
		Healthcheck: &docker.Healthcheck{Test: []string{"NONE"}},
	}
}

// masRun runs mas-cli once with the live config directory mounted.
func (m *Manager) masRun(ctx context.Context, s settings.Settings, timeout time.Duration, args ...string) (int, string, error) {
	return m.runOnce(ctx, docker.ContainerSpec{
		Image:   s.Auth.Image,
		Network: Network,
		Cmd:     args,
		User:    masUser(s),
		Binds:   []string{m.paths.host("mas") + ":/data", m.paths.host("synapse") + ":/synapse:ro"},
		Labels:  map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "mas-cli"},
	}, timeout)
}

// runMASCheck validates a candidate config with mas-cli in a throwaway container.
func (m *Manager) runMASCheck(ctx context.Context, s settings.Settings, content []byte) (string, error) {
	dir := m.masDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	_ = chownTree(dir, s.Host.UID, s.Host.GID)
	name := ".candidate-" + settings.RandomString(6) + ".yaml"
	path := filepath.Join(dir, name)
	if err := settings.WriteFileAtomic(path, content, 0o600); err != nil {
		return "", err
	}
	_ = chownTree(path, s.Host.UID, s.Host.GID)
	defer os.Remove(path)
	if err := m.ensureImage(ctx, s.Auth.Image, func(string, ...any) {}); err != nil {
		return "", err
	}
	code, out, err := m.masRun(ctx, s, 2*time.Minute, "config", "check", "-c", "/data/"+name)
	if err != nil {
		return out, err
	}
	if code != 0 {
		return out, errors.New("MAS rejected this config: " + lastErrorLine(out))
	}
	return out, nil
}

// guardMAS blocks edits that would cut MAS off from Synapse, its database
// or its keys.
func guardMAS(base, tree map[string]any, res *CheckResult) {
	keep := []struct{ path, why string }{
		{"matrix", "it's how MAS and Synapse trust each other"},
		{"database.uri", "it's MAS's database in Honeycomb's PostgreSQL"},
		{"secrets.encryption", "changing it makes every stored secret unreadable"},
		{"http.public_base", "change the sign-in address on the Sign-in page instead"},
		{"upstream_oauth2", "providers are managed on the Sign-in page"},
		{"clients", "this is Honeycomb's own sign-in client"},
	}
	for _, k := range keep {
		a, _ := yamlx.Get(base, k.path)
		b, _ := yamlx.Get(tree, k.path)
		if !yamlx.Equal(a, b) {
			res.Errors = append(res.Errors, fmt.Sprintf("%s must stay as Honeycomb sets it: %s.", k.path, k.why))
		}
	}
	listeners, _ := yamlx.Get(tree, "http.listeners")
	text, _ := yamlx.Marshal(map[string]any{"l": listeners})
	for _, port := range []int{render.MASPort, render.MASHealthPort} {
		if !strings.Contains(string(text), fmt.Sprintf(":%d", port)) {
			res.Errors = append(res.Errors, fmt.Sprintf("keep a listener on port %d; Synapse, the proxy and the health check use it.", port))
		}
	}
	if keys, _ := yamlx.Get(tree, "secrets.keys"); keys == nil {
		res.Errors = append(res.Errors, "secrets.keys is missing; MAS can't sign tokens without it.")
	}
}

// probeURL is the HTTP health check Honeycomb runs itself for containers
// whose image can't run one. It needs Honeycomb on the Docker network.
func (m *Manager) probeURL(container string) string {
	if m.Self == "" {
		return ""
	}
	if container == containerName(MASService) {
		return render.MASHealthURL()
	}
	return ""
}

var probeClient = &http.Client{Timeout: 3 * time.Second}

func probe(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := probeClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func masDatabaseSQL(s settings.Settings, fresh bool) string {
	var lines []string
	if fresh {
		lines = append(lines, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE);`, render.MASDatabase))
	}
	u, db := render.MASUser, render.MASDatabase
	lines = append(lines,
		fmt.Sprintf(`SELECT 'CREATE ROLE "%s" LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '%s')\gexec`, u, u),
		fmt.Sprintf(`ALTER ROLE "%s" WITH LOGIN PASSWORD '%s';`, u, s.Auth.Secrets.DBPassword),
		fmt.Sprintf(`SELECT 'CREATE DATABASE "%s" OWNER "%s"' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = '%s')\gexec`, db, u, db),
	)
	return strings.Join(lines, "\n")
}

// --- Turning MAS on --------------------------------------------------------------

// AuthStatus is what the Sign-in page shows.
type AuthStatus struct {
	settings.Auth
	State  string `json:"state"`
	Health string `json:"health"`
	// RedirectURL is the callback address to give each provider, with
	// {id} standing for the provider's ID.
	RedirectURL string `json:"redirectUrl"`
	// HasSecret reports, per provider ID, whether a client secret is stored.
	HasSecret map[string]bool `json:"hasSecret"`
	// Imported marks providers filled in from Synapse's own config, by ID,
	// with what to look at before using them.
	Imported map[string][]string `json:"imported"`
}

// SignInForm is the saved sign-in settings plus, before MAS is on, the
// providers Synapse signs people in with that aren't among them yet. The
// second value has the added ones' IDs, with notes.
func (m *Manager) SignInForm() (settings.Auth, map[string][]string) {
	s := m.settings.Get()
	a := s.Auth
	added := map[string][]string{}
	if a.Enabled {
		return a, added
	}
	tree, err := m.synapseTree(s)
	if err != nil {
		return a, added
	}
	a.Providers = slices.Clone(a.Providers)
	saved := len(a.Providers)
	for _, sp := range render.SynapseProviders(tree, s.ServerName) {
		if slices.ContainsFunc(a.Providers[:saved], func(p settings.Provider) bool {
			return p.ID == sp.ID || p.SynapseIdpID == sp.SynapseIdpID || (p.SynapseIdpID == "" && render.SameIssuer(p.Issuer, sp.Issuer))
		}) {
			continue
		}
		a.Providers = append(a.Providers, sp.Provider)
		added[sp.ID] = append([]string{}, sp.Notes...)
	}
	return a, added
}

// synapseTree is Synapse's effective config as a tree.
func (m *Manager) synapseTree(s settings.Settings) (map[string]any, error) {
	cfg, _, err := m.Effective("synapse", s)
	if err != nil {
		return nil, err
	}
	return yamlx.Parse(cfg)
}

func (m *Manager) Auth(ctx context.Context) AuthStatus {
	s := m.settings.Get()
	form, imported := m.SignInForm()
	s.Auth = form
	st := AuthStatus{Auth: s.Auth, State: "off", HasSecret: map[string]bool{}, Imported: imported}
	if st.Providers == nil {
		st.Providers = []settings.Provider{}
	}
	for _, p := range s.Auth.Providers {
		st.HasSecret[p.ID] = p.ClientSecret != ""
	}
	if s.Auth.PublicURL != "" {
		st.RedirectURL = strings.TrimSuffix(s.Auth.PublicURL, "/") + "/upstream/callback/{id}"
	}
	if s.Auth.Enabled {
		st.State = "not running"
		if info, err := m.docker.Inspect(ctx, containerName(MASService)); err == nil {
			st.State, st.Health = info.State.Status, info.HealthStatus()
			if u := m.probeURL(containerName(MASService)); u != "" && info.State.Running {
				st.Health = "healthy"
				if probe(ctx, u) != nil {
					st.Health = "unhealthy"
				}
			}
		}
	}
	return st
}

// EnableAuth moves every login from Synapse to MAS. Existing accounts,
// passwords and sessions are copied over with syn2mas while Synapse is
// briefly stopped, so people stay signed in. If anything fails before
// Synapse is switched over, Synapse just starts again as it was.
func (m *Manager) EnableAuth(ctx context.Context, next settings.Auth, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	if !prev.SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	if prev.Auth.Enabled {
		return errors.New("sign-in already goes through MAS")
	}
	s := prev
	next.Enabled = true
	next.Secrets = prev.Auth.Secrets
	if !next.HasMASSecrets() {
		log("Generating MAS's keys")
		sec, err := settings.NewMASSecrets()
		if err != nil {
			return err
		}
		next.Secrets = sec
	}
	if next.Image == "" {
		next.Image = settings.DefaultMASImage
	}
	s.Auth = next
	if err := s.Validate(); err != nil {
		return err
	}
	live, err := m.synapseTree(prev)
	if err != nil {
		return err
	}
	next.Secrets.PasswordPepper = ""
	if pw, ok := live["password_config"].(map[string]any); ok {
		next.Secrets.PasswordPepper, _ = pw["pepper"].(string)
	}
	next.Providers = slices.Clone(next.Providers)
	for _, name := range render.MatchSynapseProviders(next.Providers, render.SynapseProviders(live, prev.ServerName)) {
		log("Accounts linked to %s in Synapse stay linked", name)
	}
	s.Auth = next
	// Keep the secrets even if this attempt fails, so a retry matches.
	if _, err := m.settings.Update(func(cur *settings.Settings) error {
		cur.Auth.Secrets = next.Secrets
		return nil
	}); err != nil {
		return err
	}
	if err := m.ConnectSelf(ctx); err != nil {
		log("Warning: Honeycomb couldn't join the %s network (%v), so it can't check MAS's health directly", Network, err)
	}
	if err := m.ensureImage(ctx, s.Auth.Image, log); err != nil {
		return err
	}
	cfg, _, err := m.Effective(MASService, s)
	if err != nil {
		return err
	}
	log("Checking MAS's configuration")
	if res := m.check(ctx, MASService, s, cfg); !res.OK {
		return fmt.Errorf("the MAS config isn't valid: %s", strings.Join(res.Errors, "; "))
	}
	if err := m.writeMASFiles(s, cfg); err != nil {
		return err
	}
	// Find out now, not after the accounts have moved, whether Synapse takes
	// its new config.
	log("Checking Synapse's configuration for after the move")
	after := yamlx.Clone(live).(map[string]any)
	if gone := render.StripForMAS(after); len(gone) > 0 {
		log("MAS takes over from these Synapse settings: %s", strings.Join(gone, ", "))
	}
	synCfg, _, err := m.Effective("synapse", s)
	if err != nil {
		return err
	}
	if _, err := m.runSynapseCheck(ctx, s, synCfg); err != nil {
		return err
	}
	// MAS has never been live, so its database can start from empty;
	// syn2mas needs that.
	log("Preparing MAS's database")
	if err := m.psql(ctx, s, masDatabaseSQL(s, true)); err != nil {
		return err
	}
	if err := m.masStep(ctx, s, log, "Creating MAS's tables", "database", "migrate", "-c", render.MASConfigPath); err != nil {
		return err
	}
	forMove, err := yamlx.Marshal(render.Syn2masConfig(live, next.Providers))
	if err != nil {
		return err
	}
	movePath := filepath.Join(m.masDir(), ".syn2mas.yaml")
	if err := settings.WriteFileAtomic(movePath, forMove, 0o600); err != nil {
		return err
	}
	defer os.Remove(movePath)
	_ = chownTree(movePath, s.Host.UID, s.Host.GID)
	syn := []string{"--synapse-config", "/data/.syn2mas.yaml", "-c", render.MASConfigPath}
	log("Checking Synapse's accounts can move to MAS")
	code, out, err := m.masRun(ctx, s, 15*time.Minute, append([]string{"syn2mas", "check"}, syn...)...)
	if err != nil {
		return err
	}
	verdict, err := readSyn2mas(code, out)
	for _, w := range verdict.warnings {
		log("Note: %s", w)
	}
	if err != nil {
		return fmt.Errorf("Synapse's accounts can't move to MAS yet: %w", err)
	}

	log("Stopping Synapse while accounts move to MAS (about a minute)")
	if err := m.docker.Stop(ctx, containerName("synapse"), 60*time.Second); err != nil && !errors.Is(err, docker.ErrNotFound) {
		return err
	}
	restartSynapse := func(cause error) error {
		log("Starting Synapse again as it was")
		if serr := m.docker.Start(context.WithoutCancel(ctx), containerName("synapse")); serr != nil {
			return fmt.Errorf("%w; starting Synapse again also failed: %v", cause, serr)
		}
		if serr := m.waitHealthy(ctx, containerName("synapse"), log); serr != nil {
			return fmt.Errorf("%w; Synapse isn't healthy again: %v", cause, serr)
		}
		return cause
	}
	if verdict.oldMAS {
		// Rows an earlier MAS left behind. Synapse can't use them any more,
		// and syn2mas won't start while they're there.
		log("Clearing Synapse's links to an earlier MAS. A password somebody changed in that MAS isn't in Synapse; if one doesn't work, reset it on the Users page")
		if err := m.psql(ctx, s, `DELETE FROM user_external_ids WHERE auth_provider = 'oauth-delegated';`); err != nil {
			return restartSynapse(err)
		}
	}
	if err := m.masStep(ctx, s, log, "Copying accounts, passwords and sessions to MAS", append([]string{"syn2mas", "migrate"}, syn...)...); err != nil {
		return restartSynapse(err)
	}
	log("Starting MAS")
	if _, err := m.ensureContainer(ctx, m.masSpec(s, hashBytes(cfg)), log); err != nil {
		return restartSynapse(err)
	}
	if err := m.waitHealthy(ctx, containerName(MASService), log); err != nil {
		err = m.withLogs(ctx, MASService, err)
		m.removeContainer(ctx, MASService, log)
		return restartSynapse(err)
	}
	log("Switching Synapse over to MAS")
	if err := m.apply(ctx, "synapse", s, &prev, synCfg, "Sign-in moved to MAS", log); err != nil {
		// apply has put Synapse and the settings back; MAS isn't used.
		m.removeContainer(ctx, MASService, log)
		return err
	}
	if err := m.refreshBridges(ctx, s, log); err != nil {
		log("Warning: %v", err)
	}
	m.refreshSwarm(ctx, s, log)
	log("Sign-in now goes through MAS at %s", s.Auth.PublicURL)
	return nil
}

// Exit codes of `mas-cli syn2mas check`.
const (
	syn2masErrors   = 10
	syn2masWarnings = 11
)

type syn2masVerdict struct {
	warnings []string
	// oldMAS says Synapse's database has links to an earlier MAS.
	oldMAS bool
}

// readSyn2mas reads what `syn2mas check` printed: a list of errors, then one
// of warnings. Warnings alone don't stop the move, apart from sign-in systems
// that MAS has no replacement for.
func readSyn2mas(code int, out string) (syn2masVerdict, error) {
	var v syn2masVerdict
	var blockers []string
	section := ""
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.Contains(l, "===== Errors ====="):
			section = "errors"
		case strings.Contains(l, "===== Warnings ====="):
			section = "warnings"
		case !strings.HasPrefix(l, "•") || section == "":
		default:
			l = strings.TrimSpace(strings.TrimPrefix(l, "•"))
			switch {
			case section == "errors" && strings.Contains(l, "previously-configured MAS instance"):
				v.oldMAS = true
			case section == "errors" && strings.Contains(l, "the Synapse configuration does not contain this provider"):
				blockers = append(blockers, l+" Add that provider on the Sign-in page, with this ID as its Synapse provider ID (under More options).")
			case section == "errors" && strings.Contains(l, "must also be configured in the MAS configuration"):
				blockers = append(blockers, l+" On the Sign-in page, add it or set its Synapse provider ID (under More options) to this ID.")
			case section == "errors":
				blockers = append(blockers, l)
			case strings.Contains(l, "auth configuration which will need to be manually mapped"):
				blockers = append(blockers, l+" Honeycomb can't do that yet, so those people couldn't sign in.")
			default:
				v.warnings = append(v.warnings, l)
			}
		}
	}
	if len(blockers) > 0 {
		return v, errors.New(strings.Join(blockers, "; "))
	}
	switch {
	case code == 0,
		code == syn2masWarnings && len(v.warnings) > 0,
		code == syn2masErrors && v.oldMAS:
		return v, nil
	}
	return v, errors.New(lastErrorLine(out))
}

func (m *Manager) masStep(ctx context.Context, s settings.Settings, log func(string, ...any), title string, args ...string) error {
	log("%s", title)
	code, out, err := m.masRun(ctx, s, 15*time.Minute, args...)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.Contains(l, " WARN ") || strings.Contains(l, " ERROR ") {
			log("  %s", strings.TrimSpace(l))
		}
	}
	if code != 0 {
		return fmt.Errorf("%s failed: %s", strings.ToLower(title[:1])+title[1:], lastErrorLine(out))
	}
	return nil
}

// ApplyAuth saves changed sign-in settings (providers, passwords, address)
// and restarts MAS, rolling back if it doesn't come back healthy.
func (m *Manager) ApplyAuth(ctx context.Context, next settings.Auth, reason string, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.settings.Get()
	if !prev.Auth.Enabled {
		return errors.New("turn on sign-in through MAS first")
	}
	s := prev
	next.Enabled, next.Secrets = true, prev.Auth.Secrets
	if next.Image == "" {
		next.Image = prev.Auth.Image
	}
	s.Auth = next
	if err := s.Validate(); err != nil {
		return err
	}
	cfg, _, err := m.Effective(MASService, s)
	if err != nil {
		return err
	}
	return m.apply(ctx, MASService, s, &prev, cfg, reason, log)
}

// syncMAS makes MAS's database match the providers and clients in its
// config, removing ones that were deleted. MAS only adds them on start.
func (m *Manager) syncMAS(ctx context.Context, s settings.Settings, log func(string, ...any)) error {
	return m.masStep(ctx, s, log, "Updating MAS's providers", "config", "sync", "--prune", "-c", render.MASConfigPath)
}
