// Package stack owns the services Honeycomb runs: it writes their config
// files, creates and updates their containers, and applies config changes
// with validation, health checks and automatic rollback.
package stack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/browser"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/registry"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/sandbox"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// Network is the Docker network every Honeycomb service joins.
const Network = "honeycomb"

// Paths maps Honeycomb's data directory as seen inside its own container
// (Local) and on the Docker host (Host). Sibling containers are created by
// the host's Docker daemon, so their bind mounts need host paths.
type Paths struct {
	Local string
	Host  string
}

func (p Paths) local(parts ...string) string {
	return filepath.Join(append([]string{p.Local}, parts...)...)
}

func (p Paths) host(parts ...string) string {
	return filepath.Join(append([]string{p.Host}, parts...)...)
}

// Docker is the part of the Docker client the stack uses, so tests can fake it.
type Docker interface {
	Ping(ctx context.Context) error
	ImageExists(ctx context.Context, ref string) (bool, error)
	Pull(ctx context.Context, ref string, progress func(string)) error
	Create(ctx context.Context, spec docker.ContainerSpec) (string, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, timeout time.Duration) error
	Restart(ctx context.Context, id string) error
	Remove(ctx context.Context, id string) error
	Wait(ctx context.Context, id string) (int, error)
	Inspect(ctx context.Context, id string) (*docker.ContainerInfo, error)
	Logs(ctx context.Context, id string, tail int) (string, error)
	EnsureNetwork(ctx context.Context, name string) error
	CreateClosedNetwork(ctx context.Context, name string, labels map[string]string) error
	ConnectNetwork(ctx context.Context, network, container string, aliases ...string) error
	DisconnectNetwork(ctx context.Context, network, container string) error
	RemoveNetwork(ctx context.Context, name string) error
	Networks(ctx context.Context, label string) ([]string, error)
	List(ctx context.Context) ([]docker.ContainerSummary, error)
	Output(ctx context.Context, id string, limit int64) ([]byte, error)
	Converse(ctx context.Context, id string, input []byte, limit int64) (func() ([]byte, error), error)
	Attach(ctx context.Context, id string) (io.ReadWriteCloser, error)
	RemoveImage(ctx context.Context, ref string) error
}

// Manager coordinates every change to the running services.
type Manager struct {
	docker   Docker
	settings *settings.Store
	paths    Paths

	// mu serialises applies, installs and reverts.
	mu sync.Mutex

	// HealthTimeout is how long a service gets to become healthy after a change.
	HealthTimeout time.Duration

	// Self is Honeycomb's own container ID or name, when it runs in Docker.
	Self string

	// AppFiles is what people's apps keep here, for backups. Nil for none.
	AppFiles interface{ Snapshot(dir string) error }

	// Sandbox runs people's code.
	Sandbox *sandbox.Runner
	// Browser runs people's browsers.
	Browser *browser.Runner

	// Keys opens people's assistants after Swarm restarts.
	Keys *Keys

	// Registry is asked for new bridge versions.
	Registry Registry
	versions versionCache
}

func New(d Docker, st *settings.Store, p Paths) *Manager {
	m := &Manager{docker: d, settings: st, paths: p, HealthTimeout: 3 * time.Minute, Registry: registry.New("honeycomb"), Sandbox: sandbox.New(d, p.local("sandbox"), p.host("sandbox"))}
	m.Sandbox.UseWindows(p.local("windows"), p.host("windows"))
	m.Browser = browser.New(d, func() string { return m.Self }, p.local("browsers"))
	m.Keys = newKeys(p.local("swarm-keys.json"), m.askTPM)
	return m
}

// Service describes one managed service for the UI.
type Service struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Editable bool   `json:"editable"`
}

// Services lists the core services. Bridges are added per instance, see
// AllServices. MAS and Sygnal join later.
var Services = []Service{
	{Name: "postgres", Title: "PostgreSQL database"},
	{Name: "synapse", Title: "Synapse homeserver", Editable: true},
}

func containerName(svc string) string { return "honeycomb-" + svc }

// --- Synapse config --------------------------------------------------------

func (m *Manager) overridesPath(svc string) string {
	return m.paths.local("overrides", svc+".yaml")
}

// Overrides reads the stored Advanced-view overrides for a service.
func (m *Manager) Overrides(svc string) (yamlx.Overrides, error) {
	var o yamlx.Overrides
	data, err := os.ReadFile(m.overridesPath(svc))
	if errors.Is(err, os.ErrNotExist) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	tree, err := yamlx.Parse(data)
	if err != nil {
		return o, fmt.Errorf("reading %s overrides: %w", svc, err)
	}
	if set, ok := tree["set"].(map[string]any); ok {
		o.Set = set
	}
	if unset, ok := tree["unset"].([]any); ok {
		for _, u := range unset {
			o.Unset = append(o.Unset, fmt.Sprint(u))
		}
	}
	return o, nil
}

func (m *Manager) writeOverrides(svc string, o yamlx.Overrides) error {
	if o.Empty() {
		err := os.Remove(m.overridesPath(svc))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	tree := map[string]any{}
	if len(o.Set) > 0 {
		tree["set"] = o.Set
	}
	if len(o.Unset) > 0 {
		l := make([]any, len(o.Unset))
		for i, u := range o.Unset {
			l[i] = u
		}
		tree["unset"] = l
	}
	data, err := yamlx.Marshal(tree)
	if err != nil {
		return err
	}
	return settings.WriteFileAtomic(m.overridesPath(svc), data, 0o600)
}

// AllServices lists the core services followed by every bridge instance.
func AllServices(s settings.Settings) []Service {
	out := append([]Service{}, Services...)
	if s.Auth.Enabled {
		out = append(out, Service{Name: MASService, Title: "Sign-in (Matrix Authentication Service)", Editable: true})
	}
	if s.Push.Enabled {
		out = append(out, Service{Name: SygnalService, Title: "Push (Sygnal)", Editable: true})
	}
	if s.Calls.Enabled {
		out = append(out,
			Service{Name: LiveKitService, Title: "Calls (LiveKit)", Editable: true},
			Service{Name: CallsAuthService, Title: "Call tokens (lk-jwt-service)"})
	}
	if s.Swarm.Enabled {
		out = append(out, Service{Name: SwarmService, Title: "Assistant (Swarm)"})
	}
	if s.Tools.RunsSearch() {
		out = append(out, Service{Name: SearchService, Title: "Web search (SearXNG)"})
	}
	for _, b := range s.Bridges {
		title := b.Type
		if t, ok := bridges.Lookup(b.Type); ok {
			title = t.Title
		}
		if b.ID != b.Type {
			title += " (" + b.ID + ")"
		}
		out = append(out, Service{Name: BridgeService(b.ID), Title: title + " bridge", Editable: true})
	}
	return out
}

// Base returns the config Honeycomb generates for svc from settings alone
// (and, for bridges, the bridge's own example config).
func (m *Manager) Base(svc string, s settings.Settings) (map[string]any, error) {
	if svc == "synapse" {
		return render.SynapseBase(s), nil
	}
	if svc == MASService {
		if !s.Auth.HasMASSecrets() {
			return nil, errors.New("sign-in through MAS isn't set up")
		}
		return render.MASBase(s), nil
	}
	if svc == SygnalService {
		return render.SygnalBase(s), nil
	}
	if svc == LiveKitService {
		if !s.Calls.HasSecrets() {
			return nil, errors.New("calls aren't set up")
		}
		return render.LiveKitBase(s), nil
	}
	if _, ok := bridgeID(svc); ok {
		b, t, err := bridgeOf(svc, s)
		if err != nil {
			return nil, err
		}
		example, err := m.bridgeExample(bridgeImage(b, t))
		if err != nil {
			return nil, err
		}
		// The instance named after its type keeps the bridge's default user
		// prefix (whatsapp_...); others are prefixed with their own name.
		return bridges.Base(example, s, b, b.ID == b.Type), nil
	}
	return nil, fmt.Errorf("%s has no editable config", svc)
}

const bridgeHeader = `# Managed by Honeycomb. Edit this in Honeycomb's Advanced view; edits made
# here directly are replaced on the next change. The keys that connect the
# bridge to Synapse and to Honeycomb can't be changed.
`

func header(svc string) string {
	if svc == "synapse" {
		return render.SynapseHeader
	}
	if svc == MASService {
		return render.MASHeader
	}
	if svc == SygnalService {
		return render.SygnalHeader
	}
	if svc == LiveKitService {
		return render.LiveKitHeader
	}
	if _, ok := bridgeID(svc); ok {
		return bridgeHeader
	}
	return ""
}

// Effective is the YAML the service actually runs with: generated config
// plus the user's overrides.
func (m *Manager) Effective(svc string, s settings.Settings) ([]byte, yamlx.Overrides, error) {
	base, err := m.Base(svc, s)
	if err != nil {
		return nil, yamlx.Overrides{}, err
	}
	o, err := m.Overrides(svc)
	if err != nil {
		return nil, o, err
	}
	tree := o.Apply(base)
	if svc == "synapse" {
		// Imported settings can still hold an old server's sign-in setup.
		if mas, ok := base["matrix_authentication_service"]; ok {
			render.StripForMAS(tree)
			tree["matrix_authentication_service"] = mas
		} else {
			delete(tree, "matrix_authentication_service")
		}
	}
	out, err := yamlx.Marshal(tree)
	if err != nil {
		return nil, o, err
	}
	return append([]byte(header(svc)), out...), o, nil
}

func (m *Manager) configPath(svc string) string {
	if id, ok := bridgeID(svc); ok {
		return filepath.Join(m.bridgeDir(id), "config.yaml")
	}
	if svc == MASService {
		return filepath.Join(m.masDir(), "config.yaml")
	}
	if svc == SygnalService {
		return filepath.Join(m.sygnalDir(), "sygnal.yaml")
	}
	if svc == LiveKitService {
		return filepath.Join(m.callsDir(), "livekit.yaml")
	}
	return m.paths.local(svc, "homeserver.yaml")
}

// writeFiles writes a service's config (and, for Synapse, everything next to it).
func (m *Manager) writeFiles(svc string, s settings.Settings, config []byte) error {
	if _, ok := bridgeID(svc); ok {
		return m.writeBridgeFiles(svc, s, config)
	}
	if svc == MASService {
		return m.writeMASFiles(s, config)
	}
	if svc == SygnalService {
		return m.writeSygnalFiles(s, config)
	}
	if svc == LiveKitService {
		return m.writeLiveKitFiles(s, config)
	}
	return m.writeSynapseFiles(s, config)
}

// writeSynapseFiles writes everything Synapse needs next to its config and
// makes the directory writable by the service user.
func (m *Manager) writeSynapseFiles(s settings.Settings, config []byte) error {
	dir := m.paths.local("synapse")
	if err := os.MkdirAll(filepath.Join(dir, "media_store"), 0o750); err != nil {
		return err
	}
	keyPath := filepath.Join(dir, "signing.key")
	if _, err := os.Stat(keyPath); errors.Is(err, os.ErrNotExist) {
		key, err := render.NewSigningKey()
		if err != nil {
			return err
		}
		if err := settings.WriteFileAtomic(keyPath, []byte(key), 0o600); err != nil {
			return err
		}
	}
	if err := settings.WriteFileAtomic(filepath.Join(dir, "log.config"), []byte(render.SynapseLogConfigYAML), 0o640); err != nil {
		return err
	}
	if err := m.writeRegistrations(s); err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(filepath.Join(dir, "homeserver.yaml"), config, 0o640); err != nil {
		return err
	}
	return chownTree(dir, s.Host.UID, s.Host.GID)
}

// chownTree hands the service directory to the service user. It skips the
// media store's contents, which can be huge and are already owned by Synapse.
func chownTree(dir string, uid, gid int) error {
	if os.Geteuid() != 0 {
		return nil // only possible (and needed) when running as root
	}
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == "media_store" && path != dir {
			_ = os.Lchown(path, uid, gid)
			return filepath.SkipDir
		}
		if err == nil {
			err = os.Lchown(path, uid, gid)
		}
		// A running service can delete its own temporary files meanwhile.
		if path != dir && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	})
}

// --- Containers --------------------------------------------------------------

func (m *Manager) spec(svc string, s settings.Settings, configHash string) docker.ContainerSpec {
	if _, ok := bridgeID(svc); ok {
		return m.bridgeSpec(svc, s, configHash)
	}
	if svc == MASService {
		return m.masSpec(s, configHash)
	}
	if svc == SygnalService {
		return m.sygnalSpec(s, configHash)
	}
	if svc == LiveKitService {
		return m.liveKitSpec(s, configHash)
	}
	labels := map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: svc}
	switch svc {
	case "postgres":
		return docker.ContainerSpec{
			Name:    containerName(svc),
			Image:   s.Postgres.Image,
			Network: Network,
			Aliases: []string{render.PostgresContainer},
			Labels:  labels,
			Env: []string{
				"POSTGRES_USER=" + render.PostgresUser,
				"POSTGRES_PASSWORD=" + s.Postgres.Password,
				"POSTGRES_DB=" + render.PostgresDatabase,
				// Synapse requires C collation.
				"POSTGRES_INITDB_ARGS=--encoding=UTF8 --lc-collate=C --lc-ctype=C",
			},
			Binds: []string{m.paths.host("postgres") + ":/var/lib/postgresql/data"},
			Healthcheck: &docker.Healthcheck{
				Test:        []string{"CMD-SHELL", "pg_isready -U " + render.PostgresUser + " -d " + render.PostgresDatabase},
				Interval:    int64(5 * time.Second),
				Timeout:     int64(5 * time.Second),
				Retries:     5,
				StartPeriod: int64(10 * time.Second),
			},
		}
	case "synapse":
		ports := map[int]int{}
		if p := s.Proxy.Publish(s.Synapse.HostPort); p > 0 {
			ports[p] = render.SynapsePort
		}
		if sender := render.SwarmSender(s); s.Swarm.Enabled && sender != s.Swarm.Bot {
			// It's in Swarm's registration, which the config only names, and
			// Synapse reads that when it starts.
			configHash += "-" + sender
		}
		return docker.ContainerSpec{
			Name:    containerName(svc),
			Image:   s.Synapse.Image,
			Network: Network,
			Aliases: []string{render.SynapseContainer},
			Labels:  labels,
			Env: []string{
				"SYNAPSE_CONFIG_PATH=" + render.SynapseConfigPath,
				fmt.Sprintf("UID=%d", s.Host.UID),
				fmt.Sprintf("GID=%d", s.Host.GID),
				"HONEYCOMB_CONFIG_HASH=" + configHash,
			},
			Binds: []string{m.paths.host("synapse") + ":/data"},
			Ports: ports,
			// The image's own HEALTHCHECK polls /health on 8008.
		}
	}
	panic("unknown service " + svc)
}

func hashSpec(spec docker.ContainerSpec) string {
	b, _ := json.Marshal(spec)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// ensureContainer makes the running container match spec, recreating it
// only when the spec changed. It returns whether it (re)started anything.
func (m *Manager) ensureContainer(ctx context.Context, spec docker.ContainerSpec, log func(string, ...any)) (bool, error) {
	want := hashSpec(spec)
	spec.Labels[docker.SpecLabel] = want
	info, err := m.docker.Inspect(ctx, spec.Name)
	switch {
	case err == nil:
		if info.Config.Labels[docker.ManagedLabel] != "true" {
			return false, fmt.Errorf("a container named %s already exists and isn't managed by Honeycomb; rename or remove it first", spec.Name)
		}
		if info.Config.Labels[docker.SpecLabel] == want {
			if !info.State.Running {
				log("Starting %s", spec.Name)
				return true, m.docker.Start(ctx, info.ID)
			}
			return false, nil
		}
		log("Recreating %s with the updated configuration", spec.Name)
		if err := m.docker.Stop(ctx, info.ID, 30*time.Second); err != nil && !errors.Is(err, docker.ErrNotFound) {
			log("Stopping %s failed (%v); removing it anyway", spec.Name, err)
		}
		if err := m.docker.Remove(ctx, info.ID); err != nil {
			return false, err
		}
	case errors.Is(err, docker.ErrNotFound):
	default:
		return false, err
	}
	if err := m.ensureImage(ctx, spec.Image, log); err != nil {
		return false, err
	}
	id, err := m.docker.Create(ctx, spec)
	if err != nil {
		return false, err
	}
	log("Starting %s", spec.Name)
	return true, m.docker.Start(ctx, id)
}

func (m *Manager) ensureImage(ctx context.Context, ref string, log func(string, ...any)) error {
	ok, err := m.docker.ImageExists(ctx, ref)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	log("Downloading %s (this can take a few minutes)", ref)
	return m.docker.Pull(ctx, ref, nil)
}

// waitHealthy polls until the container reports healthy, or fails fast if
// it stops or turns unhealthy.
func (m *Manager) waitHealthy(ctx context.Context, name string, log func(string, ...any)) error {
	deadline := time.Now().Add(m.HealthTimeout)
	log("Waiting for %s to report healthy", name)
	probeURL := m.probeURL(name)
	for {
		info, err := m.docker.Inspect(ctx, name)
		if err != nil {
			return err
		}
		h := info.HealthStatus()
		switch {
		case info.State.Restarting:
			return fmt.Errorf("%s keeps restarting", name)
		case h == "healthy", h == "" && info.State.Running && probeURL == "":
			log("%s is healthy", name)
			return nil
		case h == "" && info.State.Running:
			if err := probe(ctx, probeURL); err == nil {
				log("%s is healthy", name)
				return nil
			}
		case h == "unhealthy":
			return fmt.Errorf("%s reported unhealthy", name)
		case !info.State.Running && !info.State.Restarting:
			return fmt.Errorf("%s stopped (exit code %d)", name, info.State.ExitCode)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s didn't become healthy within %s", name, m.HealthTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// --- Install ---------------------------------------------------------------

// Install sets up a fresh instance from the current settings.
func (m *Manager) Install(ctx context.Context, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	if err := s.Validate(); err != nil {
		return err
	}
	if err := m.docker.Ping(ctx); err != nil {
		return fmt.Errorf("can't reach Docker: %w", err)
	}
	if err := m.docker.EnsureNetwork(ctx, Network); err != nil {
		return err
	}
	for _, img := range []string{s.Postgres.Image, s.Synapse.Image} {
		if err := m.ensureImage(ctx, img, log); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(m.paths.local("postgres"), 0o700); err != nil {
		return err
	}
	if _, err := m.ensureContainer(ctx, m.spec("postgres", s, ""), log); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, containerName("postgres"), log); err != nil {
		return err
	}
	cfg, _, err := m.Effective("synapse", s)
	if err != nil {
		return err
	}
	log("Writing Synapse configuration")
	if err := m.writeSynapseFiles(s, cfg); err != nil {
		return err
	}
	res := m.check(ctx, "synapse", s, cfg)
	if !res.OK {
		return fmt.Errorf("generated Synapse config failed validation: %s", strings.Join(res.Errors, "; "))
	}
	if _, err := m.ensureContainer(ctx, m.spec("synapse", s, hashBytes(cfg)), log); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, containerName("synapse"), log); err != nil {
		return m.withLogs(ctx, "synapse", err)
	}
	if _, err := m.settings.Update(func(s *settings.Settings) error {
		s.SetupComplete = true
		return nil
	}); err != nil {
		return err
	}
	log("Honeycomb is installed")
	return nil
}

// Reconcile brings stopped or out-of-date services back in line on startup.
func (m *Manager) Reconcile(ctx context.Context, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	if !s.SetupComplete {
		return nil
	}
	s, err := m.pinBridgeImages(ctx, s)
	if err != nil {
		return err
	}
	if err := m.docker.EnsureNetwork(ctx, Network); err != nil {
		return err
	}
	if _, err := m.ensureContainer(ctx, m.spec("postgres", s, ""), log); err != nil {
		return err
	}
	if s.Auth.Enabled {
		// Synapse asks MAS about every token, so MAS goes first.
		cfg, err := os.ReadFile(m.configPath(MASService))
		if err == nil {
			_, err = m.ensureContainer(ctx, m.masSpec(s, hashBytes(cfg)), log)
		}
		if err != nil {
			log("MAS: %v", err)
		}
	}
	cfg, err := os.ReadFile(m.configPath("synapse"))
	if err != nil {
		return err
	}
	if _, err = m.ensureContainer(ctx, m.spec("synapse", s, hashBytes(cfg)), log); err != nil {
		return err
	}
	for _, b := range s.EnabledBridges() {
		svc := BridgeService(b.ID)
		cfg, err := os.ReadFile(m.configPath(svc))
		if err == nil {
			_, err = m.ensureContainer(ctx, m.spec(svc, s, hashBytes(cfg)), log)
		}
		if err != nil {
			log("Bridge %s: %v", b.ID, err)
		}
	}
	if s.Push.Enabled {
		cfg, err := os.ReadFile(m.configPath(SygnalService))
		if err == nil {
			_, err = m.ensureContainer(ctx, m.sygnalSpec(s, hashBytes(cfg)), log)
		}
		if err != nil {
			log("Sygnal: %v", err)
		}
	}
	if s.Calls.Enabled {
		cfg, err := os.ReadFile(m.configPath(LiveKitService))
		if err == nil {
			_, err = m.ensureContainer(ctx, m.liveKitSpec(s, hashBytes(cfg)), log)
		}
		if err == nil {
			_, err = m.ensureContainer(ctx, m.callsAuthSpec(s), log)
		}
		if err != nil {
			log("Calls: %v", err)
		}
	}
	if s.Swarm.Enabled {
		spec := m.swarmSpec(s)
		m.beforeSwarm(ctx, spec)
		if _, err := m.ensureContainer(ctx, spec, log); err != nil {
			log("Swarm: %v", err)
		}
	}
	m.reconcileTools(ctx, s, log)
	m.backfillAvatars(ctx, log)
	return nil
}

func (m *Manager) withLogs(ctx context.Context, svc string, err error) error {
	logs, lerr := m.docker.Logs(ctx, containerName(svc), 30)
	if lerr != nil || strings.TrimSpace(logs) == "" {
		return err
	}
	return fmt.Errorf("%w\n\nLast log lines from %s:\n%s", err, svc, stripTimestamps(logs))
}
