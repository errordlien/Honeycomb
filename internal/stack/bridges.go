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
	"github.com/errordlien/honeycomb/internal/proxy"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// Bridge services are named "bridge-<instance id>" everywhere a service
// name is used: the API, overrides, history and the container name.
const bridgePrefix = "bridge-"

// BridgeService returns the service name for a bridge instance.
func BridgeService(id string) string { return bridgePrefix + id }

func bridgeID(svc string) (string, bool) { return strings.CutPrefix(svc, bridgePrefix) }

func bridgeImage(b settings.Bridge, t bridges.Type) string {
	if b.Image != "" {
		return b.Image
	}
	return t.Image
}

// pinBridgeImages gives every bridge without an image of its own the one its
// container runs now. Honeycomb used to leave the image empty, which moved the
// bridge to a new version, and its database with it, the moment a newer
// Honeycomb started. Pinned, it waits for the Updates page like the rest.
func (m *Manager) pinBridgeImages(ctx context.Context, s settings.Settings) (settings.Settings, error) {
	pins := map[string]string{}
	for _, b := range s.Bridges {
		t, ok := bridges.Lookup(b.Type)
		if b.Image != "" || !ok {
			continue
		}
		pins[b.ID] = t.Image
		info, err := m.docker.Inspect(ctx, containerName(BridgeService(b.ID)))
		switch {
		case err == nil && repo(info.Config.Image) == repo(t.Image):
			pins[b.ID] = info.Config.Image
		case err != nil && !errors.Is(err, docker.ErrNotFound):
			return s, err
		}
	}
	if len(pins) == 0 {
		return s, nil
	}
	if _, err := m.settings.Update(func(cur *settings.Settings) error {
		next := cloneBridges(*cur)
		for i, b := range next.Bridges {
			if b.Image == "" {
				next.Bridges[i].Image = pins[b.ID]
			}
		}
		cur.Bridges = next.Bridges
		return nil
	}); err != nil {
		return s, err
	}
	return m.settings.Get(), nil
}

// bridgeOf returns the instance and its catalogue type for a service name.
func bridgeOf(svc string, s settings.Settings) (settings.Bridge, bridges.Type, error) {
	id, ok := bridgeID(svc)
	if !ok {
		return settings.Bridge{}, bridges.Type{}, fmt.Errorf("%s isn't a bridge", svc)
	}
	b, ok := s.Bridge(id)
	if !ok {
		return settings.Bridge{}, bridges.Type{}, fmt.Errorf("there's no bridge called %q", id)
	}
	t, ok := bridges.Lookup(b.Type)
	if !ok {
		return *b, t, fmt.Errorf("bridge %q has unknown type %q", id, b.Type)
	}
	return *b, t, nil
}

// --- Example configs -----------------------------------------------------------

func (m *Manager) examplePath(image string) string {
	return m.paths.local("bridges", ".examples", hashBytes([]byte(image))+".yaml")
}

// bridgeExample reads the cached example config for an image.
func (m *Manager) bridgeExample(image string) (map[string]any, error) {
	data, err := os.ReadFile(m.examplePath(image))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("the example config for %s hasn't been generated yet; enable the bridge first", image)
	}
	if err != nil {
		return nil, err
	}
	return yamlx.Parse(data)
}

// generateExample asks the bridge for its full example config, so
// every option the pinned version supports shows up in the Advanced view.
func (m *Manager) generateExample(ctx context.Context, t bridges.Type, image string, log func(string, ...any)) error {
	dest := m.examplePath(image)
	if _, err := os.Stat(dest); err == nil {
		return nil
	}
	if err := m.ensureImage(ctx, image, log); err != nil {
		return err
	}
	log("Reading %s's default configuration", t.Title)
	dir := m.paths.local("bridges", ".examples", ".gen-"+settings.RandomString(8))
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o777) // the binary may run as a non-root user
	defer os.RemoveAll(dir)
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      image,
		Entrypoint: t.ExampleCommand("/out/example.yaml"),
		Binds:      []string{m.paths.host("bridges", ".examples", filepath.Base(dir)) + ":/out"},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "bridge-example"},
	}, time.Minute)
	if err != nil {
		return err
	}
	data, rerr := os.ReadFile(filepath.Join(dir, "example.yaml"))
	if code != 0 || rerr != nil {
		return fmt.Errorf("%s couldn't write its example config (exit code %d): %s", t.Title, code, lastErrorLine(out))
	}
	if _, err := yamlx.Parse(data); err != nil {
		return fmt.Errorf("%s's example config isn't valid YAML: %w", t.Title, err)
	}
	return settings.WriteFileAtomic(dest, data, 0o600)
}

// runOnce runs a throwaway container to completion and returns its exit
// code and output.
func (m *Manager) runOnce(ctx context.Context, spec docker.ContainerSpec, timeout time.Duration) (int, string, error) {
	spec.Restart = "no"
	id, err := m.docker.Create(ctx, spec)
	if err != nil {
		return 0, "", err
	}
	defer m.docker.Remove(context.WithoutCancel(ctx), id)
	if err := m.docker.Start(ctx, id); err != nil {
		return 0, "", err
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	code, err := m.docker.Wait(waitCtx, id)
	if err != nil {
		return 0, "", err
	}
	out, _ := m.docker.Logs(ctx, id, 200)
	return code, stripTimestamps(out), nil
}

// --- Databases -----------------------------------------------------------------

// psql runs SQL against Honeycomb's PostgreSQL as the admin role, from a
// throwaway container on the Honeycomb network.
func (m *Manager) psql(ctx context.Context, s settings.Settings, sql string) error {
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Network:    Network,
		Entrypoint: []string{"sh", "-c", `printf '%s\n' "$SQL" | psql -v ON_ERROR_STOP=1 -q -h ` + render.PostgresContainer + ` -U ` + render.PostgresUser + ` -d ` + render.PostgresDatabase},
		Env:        []string{"PGPASSWORD=" + s.Postgres.Password, "SQL=" + sql},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "psql"},
	}, time.Minute)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("database command failed: %s", lastErrorLine(out))
	}
	return nil
}

// bridgeDatabaseSQL creates (or updates the password of) a bridge's role
// and database. Names and secrets only contain [a-zA-Z0-9_-].
func bridgeDatabaseSQL(b settings.Bridge) string {
	db, user := bridges.DatabaseName(b.ID), bridges.DatabaseUser(b.ID)
	return strings.Join([]string{
		fmt.Sprintf(`SELECT 'CREATE ROLE "%s" LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '%s')\gexec`, user, user),
		fmt.Sprintf(`ALTER ROLE "%s" WITH LOGIN PASSWORD '%s';`, user, b.Secrets.DBPassword),
		fmt.Sprintf(`SELECT 'CREATE DATABASE "%s" OWNER "%s"' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = '%s')\gexec`, db, user, db),
	}, "\n")
}

func dropBridgeDatabaseSQL(id string) string {
	return fmt.Sprintf("DROP DATABASE IF EXISTS \"%s\" WITH (FORCE);\nDROP ROLE IF EXISTS \"%s\";",
		bridges.DatabaseName(id), bridges.DatabaseUser(id))
}

// --- Files and containers --------------------------------------------------------

func (m *Manager) bridgeDir(id string) string { return m.paths.local("bridges", id) }

func (m *Manager) writeBridgeFiles(svc string, s settings.Settings, config []byte) error {
	id, _ := bridgeID(svc)
	dir := m.bridgeDir(id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(filepath.Join(dir, "config.yaml"), config, 0o600); err != nil {
		return err
	}
	return chownTree(dir, s.Host.UID, s.Host.GID)
}

// registrations returns the appservice registration files Synapse loads:
// one per enabled bridge, those of calls and Swarm, plus the shared double-puppet appservice, which AI
// access also uses.
func (m *Manager) registrations(s settings.Settings) (map[string][]byte, error) {
	out := map[string][]byte{}
	if s.Calls.Enabled && s.Calls.HasSecrets() {
		data, err := yamlx.Marshal(render.CallsRegistration(s))
		if err != nil {
			return nil, err
		}
		out[render.CallsRegistrationFile] = data
	}
	if s.Swarm.Enabled && s.Swarm.Used() {
		data, err := yamlx.Marshal(render.SwarmRegistration(s))
		if err != nil {
			return nil, err
		}
		out[render.SwarmRegistrationFile] = data
	}
	for _, b := range s.EnabledBridges() {
		base, err := m.Base(BridgeService(b.ID), s)
		if err != nil {
			return nil, err
		}
		reg, err := bridges.Registration(base, s, b)
		if err != nil {
			return nil, fmt.Errorf("bridge %s: %w", b.ID, err)
		}
		data, err := yamlx.Marshal(reg)
		if err != nil {
			return nil, err
		}
		out[b.ID+".yaml"] = data
	}
	if !s.NeedsDoublePuppet() {
		return out, nil
	}
	data, err := yamlx.Marshal(bridges.DoublePuppetRegistration(s))
	if err != nil {
		return nil, err
	}
	out["doublepuppet.yaml"] = data
	return out, nil
}

// writeRegistrations makes synapse/appservices match the enabled bridges.
func (m *Manager) writeRegistrations(s settings.Settings) error {
	regs, err := m.registrations(s)
	if err != nil {
		return err
	}
	dir := m.paths.local("synapse", render.AppserviceDir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	for name, data := range regs {
		if err := settings.WriteFileAtomic(filepath.Join(dir, name), data, 0o640); err != nil {
			return err
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if _, keep := regs[e.Name()]; !keep && strings.HasSuffix(e.Name(), ".yaml") {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	// Synapse runs as the service user and must be able to read them, even
	// when they're rewritten for a config check after the directory was
	// handed over.
	return chownTree(dir, s.Host.UID, s.Host.GID)
}

func (m *Manager) bridgeSpec(svc string, s settings.Settings, configHash string) docker.ContainerSpec {
	b, t, err := bridgeOf(svc, s)
	if err != nil {
		panic(err) // callers resolve the bridge first
	}
	ready := fmt.Sprintf("http://127.0.0.1:%d/_matrix/mau/ready", bridges.Port)
	run := fmt.Sprintf("chown -R %d:%d /data && exec su-exec %d:%d %s -c /data/config.yaml -n",
		s.Host.UID, s.Host.GID, s.Host.UID, s.Host.GID, t.Binary)
	return docker.ContainerSpec{
		Name:       containerName(svc),
		Image:      bridgeImage(b, t),
		Network:    Network,
		Aliases:    []string{bridges.ContainerName(b.ID)},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: svc},
		Entrypoint: []string{"/bin/sh", "-c", run},
		Env:        []string{"HONEYCOMB_CONFIG_HASH=" + configHash},
		Binds:      []string{m.paths.host("bridges", b.ID) + ":/data"},
		Healthcheck: &docker.Healthcheck{
			// Ready means the bridge has checked its registration with Synapse.
			Test:        []string{"CMD-SHELL", "wget -q -O /dev/null " + ready + " 2>/dev/null || curl -fsS -o /dev/null " + ready},
			Interval:    int64(10 * time.Second),
			Timeout:     int64(5 * time.Second),
			Retries:     3,
			StartPeriod: int64(5 * time.Second),
		},
	}
}

// --- Enable, disable, remove -------------------------------------------------------

// BridgeStatus is one bridge instance as the Bridges page shows it.
type BridgeStatus struct {
	settings.Bridge
	Title string `json:"title"`
	Image string `json:"image"`
	// Version is Image's, to show, and VersionID the same to choose it by. It
	// has no VersionID when it isn't one of mautrix's versions.
	Version   string `json:"version"`
	VersionID string `json:"versionId"`
	// Newest is the newest version, and Update how Version compares with it
	// (an ImageUpdate state).
	Newest   string `json:"newest"`
	Update   string `json:"update"`
	Failed   bool   `json:"failed"`
	State    string `json:"state"`
	Health   string `json:"health"`
	Prefix   string `json:"prefix"`
	BotUser  string `json:"botUser"`
	Editable bool   `json:"editable"`
}

// Bridges lists every bridge instance with its container state.
func (m *Manager) Bridges(ctx context.Context) []BridgeStatus {
	s := m.settings.Get()
	out := []BridgeStatus{}
	for _, b := range s.Bridges {
		st := BridgeStatus{Bridge: b, State: "disabled"}
		if t, ok := bridges.Lookup(b.Type); ok {
			st.Title, st.Image = t.Title, bridgeImage(b, t)
			st.Version, st.VersionID = imageVersion(st.Image), t.VersionID(st.Image)
			var newest string
			st.Update, newest = bridgeState(b, t, m.latestImage(t))
			st.Newest = imageVersion(newest)
			st.Failed = b.FailedImage != "" && b.FailedImage == newest
		}
		if base, err := m.Base(BridgeService(b.ID), s); err == nil {
			st.Editable = true
			st.Prefix, _ = bridges.UsernamePrefix(base)
			if bot := bridges.BotUsername(base); bot != "" {
				st.BotUser = "@" + bot + ":" + s.ServerName
			}
		}
		if info, err := m.docker.Inspect(ctx, containerName(BridgeService(b.ID))); err == nil {
			st.State, st.Health = info.State.Status, info.HealthStatus()
		} else if !errors.Is(err, docker.ErrNotFound) {
			st.State = "unknown: " + err.Error()
		} else if b.Enabled {
			st.State = "not running"
		}
		out = append(out, st)
	}
	return out
}

// NewBridge is a bridge to add.
type NewBridge struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Version pins the bridge to a version. Empty follows the newest.
	Version string `json:"version"`
	// Values are settings to start with, by path. The type's Setup ones are
	// required.
	Values map[string]any `json:"values"`
}

// AddBridge creates a new instance of a bridge type and starts it.
func (m *Manager) AddBridge(ctx context.Context, nb NewBridge, log func(string, ...any)) error {
	typeID, id := nb.Type, nb.ID
	t, ok := bridges.Lookup(typeID)
	if !ok {
		return fmt.Errorf("unknown bridge type %q", typeID)
	}
	if t.Retired != "" {
		return fmt.Errorf("the %s bridge can't be added any more", t.Title)
	}
	if err := bridges.CheckSetup(t, nb.Values); err != nil {
		return err
	}
	if UpdateChecks() && m.VersionStatus().Checked.IsZero() {
		if err := m.CheckVersions(ctx); err != nil {
			log("Warning: %v", err)
		}
	}
	image, err := m.pickImage(t, nb.Version)
	if err != nil {
		return err
	}
	if err := bridges.ValidateInstanceID(id); err != nil {
		return err
	}
	// Another type's name would give this instance that type's user prefix.
	if other, ok := bridges.Lookup(id); ok && other.ID != typeID {
		return fmt.Errorf("%q is the name of the %s bridge; pick another name", id, other.Title)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	if _, exists := s.Bridge(id); exists {
		return fmt.Errorf("there's already a bridge called %q", id)
	}
	next := s
	next.Bridges = append(append([]settings.Bridge{}, s.Bridges...), settings.Bridge{
		ID: id, Type: t.ID, Enabled: true, Image: image, Pinned: nb.Version != "", Secrets: settings.NewBridgeSecrets(),
	})
	if len(nb.Values) == 0 {
		return m.enableBridge(ctx, s, next, id, log)
	}
	// The values are overrides on the bridge's own defaults, like any edit.
	if err := m.generateExample(ctx, t, image, log); err != nil {
		return err
	}
	svc := BridgeService(id)
	before, err := m.Overrides(svc)
	if err != nil {
		return err
	}
	base, err := m.Base(svc, next)
	if err != nil {
		return err
	}
	cfg := before.Apply(base)
	if _, err := bridges.SetOptions(t.ID, cfg, nb.Values); err != nil {
		return err
	}
	if err := m.writeOverrides(svc, yamlx.Diff(base, cfg)); err != nil {
		return err
	}
	if err := m.enableBridge(ctx, s, next, id, log); err != nil {
		if werr := m.writeOverrides(svc, before); werr != nil {
			log("Couldn't put %s's settings back: %v", id, werr)
		}
		return err
	}
	return nil
}

// SetBridgeEnabled starts or stops an existing instance.
func (m *Manager) SetBridgeEnabled(ctx context.Context, id string, enabled bool, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	if _, ok := s.Bridge(id); !ok {
		return fmt.Errorf("there's no bridge called %q", id)
	}
	next := cloneBridges(s)
	b, _ := next.Bridge(id)
	b.Enabled = enabled
	if enabled {
		return m.enableBridge(ctx, s, next, id, log)
	}
	return m.disableBridge(ctx, s, next, id, log)
}

// RemoveBridge stops an instance and forgets it. With deleteData its
// database, config and history are deleted too; the logins are lost.
func (m *Manager) RemoveBridge(ctx context.Context, id string, deleteData bool, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	if _, ok := s.Bridge(id); !ok {
		return fmt.Errorf("there's no bridge called %q", id)
	}
	next := s
	next.Bridges = nil
	for _, b := range s.Bridges {
		if b.ID != id {
			next.Bridges = append(next.Bridges, b)
		}
	}
	if err := m.disableBridge(ctx, s, next, id, log); err != nil {
		return err
	}
	if !deleteData {
		log("Removed %s. Its database and files were kept in bridges/%s.", id, id)
		return nil
	}
	log("Deleting %s's database and files", id)
	if err := m.psql(ctx, next, dropBridgeDatabaseSQL(id)); err != nil {
		return err
	}
	svc := BridgeService(id)
	for _, p := range []string{m.bridgeDir(id), m.historyDir(svc), m.overridesPath(svc)} {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	log("Removed %s and deleted its data", id)
	return nil
}

func cloneBridges(s settings.Settings) settings.Settings {
	s.Bridges = append([]settings.Bridge{}, s.Bridges...)
	return s
}

// enableBridge prepares and starts bridge id from next. Synapse is
// re-applied first so it knows the registration; if the bridge doesn't come
// up, Synapse and the settings go back to prev.
func (m *Manager) enableBridge(ctx context.Context, prev, next settings.Settings, id string, log func(string, ...any)) error {
	svc := BridgeService(id)
	b, t, err := bridgeOf(svc, next)
	if err != nil {
		return err
	}
	if !prev.SetupComplete {
		return errors.New("finish installing Honeycomb first")
	}
	// Normally done at start; retried here in case Docker wasn't reachable then.
	if err := m.ConnectSelf(ctx); err != nil {
		log("Warning: Honeycomb couldn't join the %s network (%v), so logins from this page won't reach the bridge", Network, err)
	}
	image := bridgeImage(b, t)
	if err := m.ensureImage(ctx, image, log); err != nil {
		return err
	}
	if err := m.generateExample(ctx, t, image, log); err != nil {
		return err
	}
	log("Preparing %s's database", id)
	if err := m.psql(ctx, next, bridgeDatabaseSQL(b)); err != nil {
		return err
	}
	cfg, _, err := m.Effective(svc, next)
	if err != nil {
		return err
	}
	if res := m.check(ctx, svc, next, cfg); !res.OK {
		return fmt.Errorf("the bridge config isn't valid: %s", strings.Join(res.Errors, "; "))
	}
	if err := m.writeBridgeFiles(svc, next, cfg); err != nil {
		return err
	}

	log("Registering %s with Synapse", id)
	synapseCfg, _, err := m.Effective("synapse", next)
	if err != nil {
		return err
	}
	if err := m.apply(ctx, "synapse", next, &prev, synapseCfg, "Bridge "+id+" enabled", log); err != nil {
		return err
	}

	// Synapse now knows the appservice, so its media upload works.
	if saved, changed, aerr := m.ensureBotAvatar(ctx, next, id); aerr != nil {
		log("Couldn't upload the bot's avatar (%v); the bot will have no picture", aerr)
	} else if changed {
		next = saved
		if cfg, _, err = m.Effective(svc, next); err != nil {
			return err
		}
		if err := m.writeBridgeFiles(svc, next, cfg); err != nil {
			return err
		}
	}

	_, err = m.ensureContainer(ctx, m.bridgeSpec(svc, next, hashBytes(cfg)), log)
	if err == nil {
		err = m.waitHealthy(ctx, containerName(svc), log)
	}
	if err == nil {
		log("%s is running. Log in from the Bridges page.", id)
		return nil
	}
	failure := m.withLogs(ctx, svc, err)
	log("%s didn't start: %v", id, err)
	log("Undoing: unregistering %s from Synapse", id)
	m.removeContainer(ctx, svc, log)
	synapseCfg, _, rerr := m.Effective("synapse", prev)
	if rerr == nil {
		rerr = m.apply(ctx, "synapse", prev, &next, synapseCfg, "Bridge "+id+" failed to start", log)
	}
	if rerr != nil {
		return fmt.Errorf("%w; undoing also failed: %v", failure, rerr)
	}
	return fmt.Errorf("rolled back: %w", failure)
}

// disableBridge stops bridge id and re-applies Synapse with next, where the
// bridge is disabled or gone.
func (m *Manager) disableBridge(ctx context.Context, prev, next settings.Settings, id string, log func(string, ...any)) error {
	svc := BridgeService(id)
	m.removeContainer(ctx, svc, log)
	synapseCfg, _, err := m.Effective("synapse", next)
	if err != nil {
		return err
	}
	if err := m.apply(ctx, "synapse", next, &prev, synapseCfg, "Bridge "+id+" disabled", log); err != nil {
		return err
	}
	log("%s is stopped", id)
	return nil
}

func (m *Manager) removeContainer(ctx context.Context, svc string, log func(string, ...any)) {
	info, err := m.docker.Inspect(ctx, containerName(svc))
	if err != nil {
		return
	}
	if info.Config.Labels[docker.ManagedLabel] != "true" {
		return
	}
	log("Stopping %s", containerName(svc))
	_ = m.docker.Stop(ctx, info.ID, 30*time.Second)
	_ = m.docker.Remove(ctx, info.ID)
}

// refreshBridges re-renders every enabled bridge after a settings change
// (for example a new admin user) and restarts the ones whose config moved.
// A bridge that fails is reported but doesn't undo the settings change.
func (m *Manager) refreshBridges(ctx context.Context, s settings.Settings, log func(string, ...any)) error {
	var failed []string
	for _, b := range s.EnabledBridges() {
		if err := m.refreshBridge(ctx, s, b.ID, log); err != nil {
			log("Bridge %s: %v", b.ID, err)
			failed = append(failed, b.ID)
		}
	}
	if len(failed) > 0 {
		sort.Strings(failed)
		return fmt.Errorf("these bridges didn't come back: %s; check their logs", strings.Join(failed, ", "))
	}
	return nil
}

// ConnectSelf attaches Honeycomb's own container (m.Self) to the Honeycomb
// network, so it can reach the bridges' provisioning APIs by container
// name, and a reverse proxy there can reach it as "honeycomb". It's a no-op when already attached or not running in Docker.
func (m *Manager) ConnectSelf(ctx context.Context) error {
	container := m.Self
	if container == "" {
		return nil
	}
	c, ok := m.docker.(interface {
		ConnectNetwork(ctx context.Context, network, container string, aliases ...string) error
	})
	if !ok {
		return nil
	}
	if err := m.docker.EnsureNetwork(ctx, Network); err != nil {
		return err
	}
	return c.ConnectNetwork(ctx, Network, container, proxy.HoneycombContainer)
}

// Neighbours names the containers on Honeycomb's network that aren't its
// own, which is where a reverse proxy that uses container names shows up.
func (m *Manager) Neighbours(ctx context.Context) ([]string, error) {
	c, ok := m.docker.(interface {
		NetworkContainers(ctx context.Context, network string) (map[string]string, error)
	})
	if !ok {
		return nil, nil
	}
	all, err := c.NetworkContainers(ctx, Network)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for id, name := range all {
		self := m.Self != "" && (name == m.Self || strings.HasPrefix(id, m.Self))
		if !self && !strings.HasPrefix(name, "honeycomb-") {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}
