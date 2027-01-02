package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/importer"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// Importing an existing server. Honeycomb never changes the old install: it
// reads the old files through throwaway containers with the old folders
// mounted read-only, dumps the old databases, and copies everything into
// its own data folder. Going back means starting the old containers again.

// ImportSource says where the old server is.
type ImportSource struct {
	// Container is the old Synapse container. Honeycomb reads its folders
	// and network from Docker, and finds the bridges from there.
	Container string `json:"container"`
	// Folder is the host folder the old Synapse had mounted at /data, for
	// servers that don't run in Docker on this machine (or are stopped and
	// removed). Container wins when both are set.
	Folder string `json:"folder"`
	// ConfigPath is homeserver.yaml as the old Synapse saw it.
	ConfigPath string `json:"configPath"`
	// DBHost and DBPort replace the database address from homeserver.yaml,
	// when Honeycomb can't reach it by that name.
	DBHost string `json:"dbHost"`
	DBPort int    `json:"dbPort"`
	// Bridges maps an appservice ID to where that bridge's files are, when
	// Honeycomb can't find its container from the registration's URL.
	Bridges map[string]ImportBridgeSource `json:"bridges"`
	// Skip lists appservice IDs to leave behind.
	Skip []string `json:"skip"`
}

type ImportBridgeSource struct {
	Container string `json:"container"`
	Folder    string `json:"folder"`
}

// ImportOptions are the choices made in the wizard before importing.
type ImportOptions struct {
	// AdminUser is the old account that becomes Honeycomb's admin user.
	AdminUser string `json:"adminUser"`
	// StopOld stops the old containers first. They're never removed.
	StopOld bool `json:"stopOld"`
	// SynapseHostPort, UID, GID and Proxy are the few settings the old
	// server can't tell Honeycomb. Zero keeps Honeycomb's.
	SynapseHostPort int    `json:"synapseHostPort"`
	UID             int    `json:"uid"`
	GID             int    `json:"gid"`
	Proxy           string `json:"proxy"`
	// ProxyAddress is the server's address for a proxy that goes through its
	// ports (settings.Proxy.Upstream).
	ProxyAddress string `json:"proxyAddress"`
}

// ImportPlan is the dry run.
type ImportPlan struct {
	Container   string           `json:"container,omitempty"`
	Image       string           `json:"image,omitempty"`
	Running     bool             `json:"running"`
	Synapse     importer.Synapse `json:"synapse"`
	SigningKey  string           `json:"signingKey"`
	Users       int              `json:"users"`
	Admins      []string         `json:"admins"`
	Rooms       int              `json:"rooms"`
	DBBytes     int64            `json:"dbBytes"`
	DBInUse     int              `json:"dbInUse"`
	DBError     string           `json:"dbError,omitempty"`
	DBVersion   string           `json:"dbVersion,omitempty"`
	MediaBytes  int64            `json:"mediaBytes"`
	MediaError  string           `json:"mediaError,omitempty"`
	Bridges     []ImportBridge   `json:"bridges"`
	Appservices []importer.Note  `json:"appservices"`
	Blockers    []string         `json:"blockers"`
	Warnings    []string         `json:"warnings"`
	OK          bool             `json:"ok"`

	// What the run needs and the UI doesn't.
	mounts  []mount
	network string
}

// ImportBridge is one old bridge in the dry run.
type ImportBridge struct {
	// ID is the Honeycomb instance it becomes.
	ID        string          `json:"id"`
	Title     string          `json:"title"`
	Container string          `json:"container,omitempty"`
	Image     string          `json:"image,omitempty"`
	Running   bool            `json:"running"`
	Bridge    importer.Bridge `json:"bridge"`
	Logins    int             `json:"logins"`
	DBBytes   int64           `json:"dbBytes"`
	DBInUse   int             `json:"dbInUse"`
	DBError   string          `json:"dbError,omitempty"`

	mounts  []mount
	network string
}

type mount struct{ source, dest string }

const importLabel = "import"

func (m *Manager) importDir(parts ...string) string {
	return m.paths.local(append([]string{"import"}, parts...)...)
}

// ImportCandidates lists the containers that look like an old Synapse:
// everything that isn't Honeycomb's own, Synapse-looking images first.
func (m *Manager) ImportCandidates(ctx context.Context) ([]docker.ContainerSummary, error) {
	all, err := m.docker.List(ctx)
	if err != nil {
		return nil, err
	}
	out := []docker.ContainerSummary{}
	for _, c := range all {
		if c.Labels[docker.ManagedLabel] == "true" || strings.Contains(c.Image, "honeycomb") || strings.Contains(c.Image, "socket-proxy") {
			continue
		}
		out = append(out, c)
	}
	score := func(c docker.ContainerSummary) int {
		if strings.Contains(c.Image, "synapse") {
			return 0
		}
		if strings.Contains(c.Image, "mautrix") {
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool { return score(out[i]) < score(out[j]) })
	return out, nil
}

// container reads an old container's mounts, network and image.
func (m *Manager) oldContainer(ctx context.Context, name string) ([]mount, string, string, bool, error) {
	info, err := m.docker.Inspect(ctx, name)
	if err != nil {
		if errors.Is(err, docker.ErrNotFound) {
			return nil, "", "", false, fmt.Errorf("there's no container called %q", name)
		}
		return nil, "", "", false, err
	}
	if info.Config.Labels[docker.ManagedLabel] == "true" {
		return nil, "", "", false, fmt.Errorf("%s is one of Honeycomb's own containers", name)
	}
	var ms []mount
	for _, mt := range info.Mounts {
		if mt.Source != "" && mt.Destination != "" {
			ms = append(ms, mount{mt.Source, mt.Destination})
		}
	}
	network := ""
	nets := make([]string, 0, len(info.NetworkSettings.Networks))
	for n := range info.NetworkSettings.Networks {
		nets = append(nets, n)
	}
	sort.Strings(nets)
	if len(nets) > 0 {
		network = nets[0]
	}
	return ms, network, info.Config.Image, info.State.Running, nil
}

// hostPath turns a path inside the old container into a host path.
func hostPath(ms []mount, p string) (string, bool) {
	best := -1
	for i, mt := range ms {
		d := strings.TrimSuffix(mt.dest, "/")
		if p == d || strings.HasPrefix(p, d+"/") {
			if best < 0 || len(d) > len(strings.TrimSuffix(ms[best].dest, "/")) {
				best = i
			}
		}
	}
	if best < 0 {
		return "", false
	}
	d := strings.TrimSuffix(ms[best].dest, "/")
	return filepath.Join(ms[best].source, strings.TrimPrefix(p, d)), true
}

// stage copies files from the old server's folders into Honeycomb's import
// folder, read-only on the old side. files maps a name in the import folder
// to a path inside the old container. Missing files are left out.
func (m *Manager) stage(ctx context.Context, s settings.Settings, ms []mount, files map[string]string) (map[string]bool, error) {
	if err := os.MkdirAll(m.importDir(), 0o700); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	binds := []string{m.paths.host("import") + ":/to"}
	var script []string
	got := map[string]bool{}
	for i, n := range names {
		hp, ok := hostPath(ms, files[n])
		if !ok {
			continue
		}
		binds = append(binds, fmt.Sprintf("%s:/src/%d:ro", filepath.Dir(hp), i))
		src := fmt.Sprintf("/src/%d/%s", i, filepath.Base(hp))
		script = append(script, fmt.Sprintf("if [ -f %s ]; then cp %s %s && echo %s; fi", shQuote(src), shQuote(src), shQuote("/to/"+n), shQuote("ok:"+n)))
	}
	if len(script) == 0 {
		return got, nil
	}
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Entrypoint: []string{"sh", "-c", strings.Join(script, "\n") + "\nchmod -R go-rwx /to"},
		Binds:      binds,
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: importLabel},
	}, 10*time.Minute)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("reading the old files failed: %s", lastErrorLine(out))
	}
	for _, l := range strings.Split(out, "\n") {
		if n, ok := strings.CutPrefix(strings.TrimSpace(l), "ok:"); ok {
			got[n] = true
		}
	}
	return got, nil
}

// pgEnv is the libpq environment for an old database.
func pgEnv(d importer.Database) []string {
	if d.URI != "" {
		return []string{"PGURI=" + d.URI}
	}
	return []string{
		"PGHOST=" + d.Host, "PGPORT=" + strconv.Itoa(d.Port), "PGUSER=" + d.User,
		"PGPASSWORD=" + d.Password, "PGDATABASE=" + d.Name,
		"PGURI=postgresql://", "PGCONNECT_TIMEOUT=10",
	}
}

// oldSQL runs a query on an old database and returns its rows.
func (m *Manager) oldSQL(ctx context.Context, s settings.Settings, network string, d importer.Database, sql string) ([]string, error) {
	if network == "" {
		network = Network
	}
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Network:    network,
		Entrypoint: []string{"sh", "-c", `printf '%s\n' "$SQL" | psql -X -At -v ON_ERROR_STOP=1 "$PGURI"`},
		Env:        append(pgEnv(d), "SQL="+sql, "PGCONNECT_TIMEOUT=10"),
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: importLabel},
	}, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, errors.New(lastErrorLine(out))
	}
	var rows []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			rows = append(rows, l)
		}
	}
	return rows, nil
}

// duBytes measures a folder of the old server.
func (m *Manager) duBytes(ctx context.Context, s settings.Settings, ms []mount, p string) (int64, error) {
	hp, ok := hostPath(ms, p)
	if !ok {
		return 0, fmt.Errorf("%s isn't in any folder the old container had mounted", p)
	}
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Entrypoint: []string{"sh", "-c", "[ -d /m ] && du -sk /m | cut -f1"},
		Binds:      []string{hp + ":/m:ro"},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: importLabel},
	}, 10*time.Minute)
	if err != nil {
		return 0, err
	}
	kb, perr := strconv.ParseInt(strings.TrimSpace(lastLine(out)), 10, 64)
	if code != 0 || perr != nil {
		return 0, fmt.Errorf("%s (%s on the host) isn't a folder", p, hp)
	}
	return kb * 1024, nil
}

// shQuote quotes s for sh, so paths from the old config can't run commands.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

var signingKeyRe = regexp.MustCompile(`^ed25519 (a_[A-Za-z0-9_]+) [A-Za-z0-9+/]{43}=?$`)

// InspectImport is the dry run: it reads everything and changes nothing.
func (m *Manager) InspectImport(ctx context.Context, src ImportSource, log func(string, ...any)) (*ImportPlan, error) {
	s := m.settings.Get()
	if s.SetupComplete {
		return nil, errors.New("Honeycomb is already installed. Import into a fresh Honeycomb, with an empty data folder")
	}
	if err := m.docker.Ping(ctx); err != nil {
		return nil, fmt.Errorf("can't reach Docker: %w", err)
	}
	if err := m.ensureImage(ctx, s.Postgres.Image, log); err != nil {
		return nil, err
	}
	plan := &ImportPlan{}
	switch {
	case src.Container != "":
		ms, network, image, running, err := m.oldContainer(ctx, src.Container)
		if err != nil {
			return nil, err
		}
		plan.Container, plan.Image, plan.Running, plan.mounts, plan.network = src.Container, image, running, ms, network
	case src.Folder != "":
		if !filepath.IsAbs(src.Folder) {
			return nil, errors.New("the folder must be a full path on this machine, like /mnt/user/appdata/synapse")
		}
		plan.mounts = []mount{{src.Folder, "/data"}}
	default:
		return nil, errors.New("choose the old Synapse container, or enter its data folder")
	}
	cfgPath := src.ConfigPath
	if cfgPath == "" {
		cfgPath = "/data/homeserver.yaml"
	}
	// Start from a clean import folder each time.
	if err := os.RemoveAll(m.importDir()); err != nil {
		return nil, err
	}
	log("Reading %s", cfgPath)
	got, err := m.stage(ctx, s, plan.mounts, map[string]string{"homeserver.yaml": cfgPath})
	if err != nil {
		return nil, err
	}
	if !got["homeserver.yaml"] {
		where := cfgPath
		if hp, ok := hostPath(plan.mounts, cfgPath); ok {
			where += " (" + hp + " on this machine)"
		}
		return nil, fmt.Errorf("couldn't find homeserver.yaml at %s", where)
	}
	data, err := os.ReadFile(m.importDir("homeserver.yaml"))
	if err != nil {
		return nil, err
	}
	cfg, err := yamlx.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("homeserver.yaml isn't valid YAML: %w", err)
	}
	plan.Synapse = importer.ParseSynapse(cfg, cfgPath)
	syn := &plan.Synapse
	if src.DBHost != "" {
		syn.Database.Host = src.DBHost
	}
	if src.DBPort != 0 {
		syn.Database.Port = src.DBPort
	}
	plan.Blockers = append(plan.Blockers, syn.Blockers...)
	plan.Warnings = append(plan.Warnings, syn.Warnings...)

	// Signing key.
	files := map[string]string{"signing.key": syn.SigningKeyPath}
	if syn.Database.Kind == "sqlite" {
		files["homeserver.db"] = syn.Database.Path
		files["homeserver.db-wal"] = syn.Database.Path + "-wal"
	}
	for i, f := range syn.AppserviceFiles {
		files[fmt.Sprintf("appservice-%d.yaml", i)] = f
	}
	got, err = m.stage(ctx, s, plan.mounts, files)
	if err != nil {
		return nil, err
	}
	if !got["signing.key"] {
		plan.Blockers = append(plan.Blockers, "Couldn't find the signing key at "+syn.SigningKeyPath+". Without it other servers won't trust this one any more.")
	} else if key, err := os.ReadFile(m.importDir("signing.key")); err == nil {
		lines := strings.Split(strings.TrimSpace(string(key)), "\n")
		sm := signingKeyRe.FindStringSubmatch(strings.TrimSpace(lines[0]))
		if sm == nil {
			plan.Blockers = append(plan.Blockers, "The signing key file isn't in Synapse's format (ed25519 a_xxxx ...).")
		} else {
			plan.SigningKey = "ed25519:" + sm[1]
		}
	}

	// Database.
	switch syn.Database.Kind {
	case "postgres":
		log("Looking at Synapse's database on %s", syn.Database.Host)
		m.inspectSynapseDB(ctx, s, plan)
	case "sqlite":
		if !got["homeserver.db"] {
			plan.Blockers = append(plan.Blockers, "Couldn't find the SQLite database at "+syn.Database.Path+".")
		} else {
			if fi, err := os.Stat(m.importDir("homeserver.db")); err == nil {
				plan.DBBytes = fi.Size()
			}
			m.inspectSQLite(ctx, s, plan, log)
		}
	}

	// Media.
	log("Measuring the media folder")
	if n, err := m.duBytes(ctx, s, plan.mounts, syn.MediaPath); err != nil {
		plan.MediaError = err.Error()
		plan.Warnings = append(plan.Warnings, "Couldn't read the media folder: "+err.Error()+". Uploaded files and avatars won't be copied.")
	} else {
		plan.MediaBytes = n
	}

	// Bridges, found from their registrations.
	skip := map[string]bool{}
	for _, id := range src.Skip {
		skip[id] = true
	}
	taken := map[string]bool{}
	for i, f := range syn.AppserviceFiles {
		name := fmt.Sprintf("appservice-%d.yaml", i)
		if !got[name] {
			plan.Appservices = append(plan.Appservices, importer.Note{Key: f, What: "the file couldn't be read, so it's left behind"})
			continue
		}
		data, _ := os.ReadFile(m.importDir(name))
		tree, err := yamlx.Parse(data)
		if err != nil {
			plan.Appservices = append(plan.Appservices, importer.Note{Key: f, What: "not valid YAML, left behind"})
			continue
		}
		reg, err := importer.ParseRegistration(tree)
		if err != nil {
			plan.Appservices = append(plan.Appservices, importer.Note{Key: f, What: err.Error() + ", left behind"})
			continue
		}
		if skip[reg.ID] {
			plan.Appservices = append(plan.Appservices, importer.Note{Key: reg.ID, What: "left behind, as you chose"})
			continue
		}
		if reg.URL == "" || reg.URL == "null" {
			plan.Appservices = append(plan.Appservices, importer.Note{Key: reg.ID, What: "has no URL (usually double puppeting); Honeycomb sets up its own, so it's left behind"})
			continue
		}
		log("Looking at the %s appservice", reg.ID)
		b, ok := m.inspectBridge(ctx, s, plan, reg, src.Bridges[reg.ID], taken, log)
		if !ok {
			continue
		}
		plan.Bridges = append(plan.Bridges, b)
	}
	if len(plan.Admins) == 0 && plan.DBError == "" && syn.Database.Kind == "postgres" {
		plan.Warnings = append(plan.Warnings, "No account on the old server is a server admin. Pick the account that should manage bridges after the import.")
	}
	plan.OK = len(plan.Blockers) == 0
	for _, b := range plan.Bridges {
		if len(b.Bridge.Blockers) > 0 {
			plan.OK = false
		}
	}
	return plan, nil
}

func (m *Manager) inspectSynapseDB(ctx context.Context, s settings.Settings, plan *ImportPlan) {
	d := plan.Synapse.Database
	rows, err := m.oldSQL(ctx, s, plan.network, d, strings.Join([]string{
		"SELECT current_setting('server_version');",
		"SELECT pg_database_size(current_database());",
		"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid();",
		"SELECT count(*) FROM users WHERE deactivated = 0 AND appservice_id IS NULL;",
		"SELECT count(*) FROM rooms;",
		"SELECT string_agg(name, ' ' ORDER BY name) FROM users WHERE admin = 1 AND deactivated = 0;",
	}, "\n"))
	if err != nil {
		plan.DBError = err.Error()
		plan.Blockers = append(plan.Blockers, fmt.Sprintf("Couldn't read Synapse's database at %s:%d (%s). If Honeycomb can't reach it by that name, enter the database's address on this machine.", d.Host, d.Port, err))
		return
	}
	if len(rows) < 5 {
		plan.DBError = "unexpected answer from the database"
		plan.Blockers = append(plan.Blockers, "Synapse's database answered, but doesn't look like a Synapse database.")
		return
	}
	plan.DBVersion = rows[0]
	plan.DBBytes, _ = strconv.ParseInt(rows[1], 10, 64)
	plan.DBInUse, _ = strconv.Atoi(rows[2])
	plan.Users, _ = strconv.Atoi(rows[3])
	plan.Rooms, _ = strconv.Atoi(rows[4])
	if len(rows) > 5 {
		plan.Admins = strings.Fields(rows[5])
	}
	if major, _ := strconv.Atoi(strings.SplitN(plan.DBVersion, ".", 2)[0]); major > 17 {
		plan.Blockers = append(plan.Blockers, fmt.Sprintf("The old database runs PostgreSQL %s, newer than Honeycomb's 17, so it can't be copied in.", plan.DBVersion))
	}
}

// inspectSQLite counts accounts in a staged SQLite database, with the
// Python that comes with Synapse's image.
func (m *Manager) inspectSQLite(ctx context.Context, s settings.Settings, plan *ImportPlan, log func(string, ...any)) {
	if err := m.ensureImage(ctx, s.Synapse.Image, log); err != nil {
		plan.DBError = err.Error()
		return
	}
	// A copy, so the write-ahead log is read in too.
	script := `import os, shutil, sqlite3
for f in ("homeserver.db", "homeserver.db-wal"):
    if os.path.exists("/import/" + f): shutil.copy("/import/" + f, "/tmp/" + f)
c = sqlite3.connect("/tmp/homeserver.db")
q = lambda s: c.execute(s).fetchall()
print(q("SELECT count(*) FROM users WHERE deactivated = 0 AND appservice_id IS NULL")[0][0])
print(q("SELECT count(*) FROM rooms")[0][0])
print(" ".join(sorted(r[0] for r in q("SELECT name FROM users WHERE admin = 1 AND deactivated = 0"))) or "-")
print(q("SELECT count(*) FROM background_updates")[0][0])`
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Synapse.Image,
		Entrypoint: []string{"python", "-c", script},
		Binds:      []string{m.paths.host("import") + ":/import:ro"},
		User:       "0:0",
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: importLabel},
	}, 2*time.Minute)
	if err == nil && code != 0 {
		err = errors.New(lastErrorLine(out))
	}
	if err != nil {
		plan.DBError = err.Error()
		plan.Blockers = append(plan.Blockers, "Couldn't read the SQLite database: "+err.Error())
		return
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 4 {
		return
	}
	n := len(lines)
	plan.Users, _ = strconv.Atoi(strings.TrimSpace(lines[n-4]))
	plan.Rooms, _ = strconv.Atoi(strings.TrimSpace(lines[n-3]))
	if a := strings.TrimSpace(lines[n-2]); a != "-" {
		plan.Admins = strings.Fields(a)
	}
	// synapse_port_db refuses to run while Synapse has database updates
	// left to do.
	if pending, _ := strconv.Atoi(strings.TrimSpace(lines[n-1])); pending > 0 {
		plan.Blockers = append(plan.Blockers, fmt.Sprintf("The old Synapse is still updating its SQLite database (%d updates left). Leave it running until they finish, usually a few minutes, then run the dry run again.", pending))
	}
}

func (m *Manager) inspectBridge(ctx context.Context, s settings.Settings, plan *ImportPlan, reg importer.Registration, where ImportBridgeSource, taken map[string]bool, log func(string, ...any)) (ImportBridge, bool) {
	ib := ImportBridge{}
	var err error
	var image string
	switch {
	case where.Container != "":
		ib.Container = where.Container
	case where.Folder != "":
		ib.mounts = []mount{{where.Folder, "/data"}}
	default:
		ib.Container = reg.Host()
	}
	if ib.Container != "" {
		ib.mounts, ib.network, image, ib.Running, err = m.oldContainer(ctx, ib.Container)
		if err != nil {
			if where.Container == "" && !looksLikeBridge(reg) {
				plan.Appservices = append(plan.Appservices, importer.Note{Key: reg.ID, What: "isn't a bridge Honeycomb knows, so it's left behind"})
				return ib, false
			}
			ib.ID = reg.ID
			ib.Bridge = importer.Bridge{Registration: reg, Blockers: []string{fmt.Sprintf("Couldn't find its container (%v). Choose its container or enter its data folder, or leave it behind.", err)}}
			return ib, true
		}
		ib.Image = image
	}
	if ib.network == "" {
		ib.network = plan.network
	}
	prefix := "bridge-" + safeName(reg.ID) + "-"
	got, err := m.stage(ctx, s, ib.mounts, map[string]string{prefix + "config.yaml": "/data/config.yaml"})
	var cfg map[string]any
	if err == nil && got[prefix+"config.yaml"] {
		data, _ := os.ReadFile(m.importDir(prefix + "config.yaml"))
		cfg, err = yamlx.Parse(data)
	} else if err == nil {
		err = errors.New("there's no config.yaml in its /data folder")
	}
	typeID, note := importer.DetectType(image, cfg, reg)
	if !looksLikeBridge(reg) && typeID == "" && cfg == nil {
		plan.Appservices = append(plan.Appservices, importer.Note{Key: reg.ID, What: "isn't a bridge Honeycomb knows, so it's left behind"})
		return ib, false
	}
	if err != nil {
		ib.ID = reg.ID
		ib.Bridge = importer.Bridge{Type: typeID, Registration: reg, Blockers: []string{"Couldn't read its config: " + err.Error()}}
		return ib, true
	}
	var example map[string]any
	t, known := bridges.Lookup(typeID)
	if known {
		ib.Title = t.Title
		img := t.Image
		if exErr := m.generateExample(ctx, t, img, log); exErr == nil {
			example, _ = m.bridgeExample(img)
		} else {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("Couldn't read the default settings of Honeycomb's %s bridge (%v), so the old settings can't be compared.", t.Title, exErr))
		}
	}
	ib.Bridge = importer.ParseBridge(typeID, note, cfg, example, reg)
	ib.ID = instanceID(typeID, reg.ID, taken)
	taken[ib.ID] = true

	switch ib.Bridge.Database.Kind {
	case "postgres":
		rows, qerr := m.oldSQL(ctx, s, ib.network, ib.Bridge.Database, strings.Join([]string{
			"SELECT pg_database_size(current_database());",
			"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid();",
			"SELECT count(*) FROM user_login;",
		}, "\n"))
		if qerr != nil {
			ib.DBError = qerr.Error()
			ib.Bridge.Blockers = append(ib.Bridge.Blockers, fmt.Sprintf("Couldn't read its database at %s:%d (%s).", ib.Bridge.Database.Host, ib.Bridge.Database.Port, qerr))
		} else if len(rows) == 3 {
			ib.DBBytes, _ = strconv.ParseInt(rows[0], 10, 64)
			ib.DBInUse, _ = strconv.Atoi(rows[1])
			ib.Logins, _ = strconv.Atoi(rows[2])
		}
	case "sqlite":
		g, serr := m.stage(ctx, s, ib.mounts, map[string]string{prefix + "bridge.db": ib.Bridge.Database.Path, prefix + "bridge.db-wal": ib.Bridge.Database.Path + "-wal"})
		if serr != nil || !g[prefix+"bridge.db"] {
			ib.Bridge.Blockers = append(ib.Bridge.Blockers, "Couldn't find its SQLite database at "+ib.Bridge.Database.Path+".")
		} else if fi, err := os.Stat(m.importDir(prefix + "bridge.db")); err == nil {
			ib.DBBytes = fi.Size()
		}
	}
	return ib, true
}

func looksLikeBridge(reg importer.Registration) bool {
	t, _ := importer.DetectType("", nil, reg)
	return t != ""
}

var unsafeRe = regexp.MustCompile(`[^a-z0-9]+`)

func safeName(s string) string { return unsafeRe.ReplaceAllString(strings.ToLower(s), "") }

// instanceID picks the Honeycomb instance name: the type's own name when
// it's free, so it shows as plain "WhatsApp".
func instanceID(typeID, regID string, taken map[string]bool) string {
	if typeID != "" && !taken[typeID] {
		return typeID
	}
	if id := safeName(regID); bridges.ValidateInstanceID(id) == nil && !taken[id] {
		if other, ok := bridges.Lookup(id); !ok || other.ID == typeID {
			return id
		}
	}
	base := typeID
	if base == "" {
		base = "bridge"
	}
	for n := 2; ; n++ {
		id := fmt.Sprintf("%s%d", base, n)
		if !taken[id] {
			return id
		}
	}
}

// --- Running the import --------------------------------------------------------

// Import moves the old server into Honeycomb. It reads everything again
// first, so what it does matches a fresh dry run.
func (m *Manager) Import(ctx context.Context, src ImportSource, opts ImportOptions, log func(string, ...any)) error {
	log("Reading the old server again")
	plan, err := m.InspectImport(ctx, src, log)
	if err != nil {
		return err
	}
	if !plan.OK {
		var all []string
		all = append(all, plan.Blockers...)
		for _, b := range plan.Bridges {
			for _, e := range b.Bridge.Blockers {
				all = append(all, b.ID+": "+e)
			}
		}
		return fmt.Errorf("the dry run found problems: %s", strings.Join(all, " "))
	}
	syn := plan.Synapse
	if opts.AdminUser == "" && len(plan.Admins) > 0 {
		opts.AdminUser = plan.Admins[0]
	}
	if opts.AdminUser != "" && !strings.HasSuffix(opts.AdminUser, ":"+syn.ServerName) {
		return fmt.Errorf("the admin user must be an account on %s", syn.ServerName)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	defer os.RemoveAll(m.importDir())

	// The old services must be stopped, or messages that arrive during the
	// copy would be lost.
	old := []string{}
	if plan.Container != "" && plan.Running {
		old = append(old, plan.Container)
	}
	for _, b := range plan.Bridges {
		if b.Container != "" && b.Running {
			old = append(old, b.Container)
		}
	}
	if len(old) > 0 {
		if !opts.StopOld {
			return fmt.Errorf("stop the old containers first (%s), or let Honeycomb stop them", strings.Join(old, ", "))
		}
		for _, c := range old {
			log("Stopping the old %s (it isn't removed)", c)
			if err := m.docker.Stop(ctx, c, time.Minute); err != nil && !errors.Is(err, docker.ErrNotFound) {
				return fmt.Errorf("stopping %s: %w", c, err)
			}
		}
	}
	s := m.settings.Get()
	// SQLite files were read while the old services may have been running;
	// read them again now they're stopped.
	resync := map[string]string{}
	if syn.Database.Kind == "sqlite" {
		os.Remove(m.importDir("homeserver.db-wal"))
		resync["homeserver.db"] = syn.Database.Path
		resync["homeserver.db-wal"] = syn.Database.Path + "-wal"
	}
	if len(resync) > 0 {
		if _, err := m.stage(ctx, s, plan.mounts, resync); err != nil {
			return err
		}
	}
	for _, ib := range plan.Bridges {
		if ib.Bridge.Database.Kind != "sqlite" {
			continue
		}
		prefix := "bridge-" + safeName(ib.Bridge.Registration.ID) + "-"
		os.Remove(m.importDir(prefix + "bridge.db-wal"))
		if _, err := m.stage(ctx, s, ib.mounts, map[string]string{prefix + "bridge.db": ib.Bridge.Database.Path, prefix + "bridge.db-wal": ib.Bridge.Database.Path + "-wal"}); err != nil {
			return err
		}
	}
	if syn.Database.Kind == "postgres" {
		var rows []string
		// What was just stopped may take a moment to be gone from there.
		for tries := 0; ; tries++ {
			var err error
			if rows, err = m.oldSQL(ctx, s, plan.network, syn.Database, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid();"); err != nil {
				return fmt.Errorf("Synapse's old database: %w", err)
			}
			if len(rows) != 1 || rows[0] == "0" || tries == 5 {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		if len(rows) == 1 && rows[0] != "0" {
			return fmt.Errorf("something is still connected to Synapse's old database (%s connections). Stop the old Synapse and its workers first", rows[0])
		}
	}

	// Settings from the old server. Everything else keeps Honeycomb's
	// defaults and the choices from the wizard.
	next := s
	next.ServerName = syn.ServerName
	next.PublicBaseURL = syn.PublicBaseURL
	next.AdminUser = opts.AdminUser
	next.Registration = settings.Registration{Open: syn.OpenRegistration, RequireToken: syn.RequireToken}
	next.Synapse.MaxUploadMB = syn.MaxUploadMB
	next.Synapse.Presence = syn.Presence
	next.Synapse.URLPreviews = syn.URLPreviews
	next.Synapse.Federation = syn.Federation
	next.Synapse.AdminContact = syn.AdminContact
	next.Synapse.ScheduledSend = true
	if opts.SynapseHostPort > 0 {
		next.Synapse.HostPort = opts.SynapseHostPort
	}
	if opts.UID > 0 {
		next.Host.UID = opts.UID
	}
	if opts.GID > 0 {
		next.Host.GID = opts.GID
	}
	if opts.Proxy != "" {
		next.Proxy.Kind = opts.Proxy
	}
	if opts.ProxyAddress != "" {
		next.Proxy.Upstream = opts.ProxyAddress
	}
	if syn.MacaroonKey != "" {
		next.Secrets.MacaroonKey = syn.MacaroonKey
	}
	if syn.FormSecret != "" {
		next.Secrets.FormSecret = syn.FormSecret
	}
	if syn.RegistrationSecret != "" {
		next.Secrets.RegistrationSecret = syn.RegistrationSecret
	}
	next.Bridges = nil
	for _, ib := range plan.Bridges {
		b := ib.Bridge
		sec := settings.NewBridgeSecrets()
		sec.ASToken, sec.HSToken = b.Registration.ASToken, b.Registration.HSToken
		if b.Registration.SenderLocalpart != "" {
			sec.SenderLocalpart = b.Registration.SenderLocalpart
		}
		if b.PickleKey != "" {
			sec.PickleKey = b.PickleKey
		}
		bt, _ := bridges.Lookup(b.Type)
		nb := settings.Bridge{
			ID: ib.ID, Type: b.Type, Enabled: true, Image: bt.Image, Secrets: sec,
			UsernameTemplate: b.UsernameTemplate, BotUsername: b.BotUsername,
		}
		// An avatar uploaded to this server stays; one fetched from
		// elsewhere (mautrix's defaults live on maunium.net) is replaced by
		// Honeycomb's own, kept locally.
		if strings.HasPrefix(b.BotAvatar, "mxc://"+syn.ServerName+"/") {
			nb.BotAvatar = b.BotAvatar
		}
		if b.Registration.ID != ib.ID {
			nb.AppserviceID = b.Registration.ID
		}
		next.Bridges = append(next.Bridges, nb)
	}
	if next.DoublePuppet.ASToken == "" {
		next.DoublePuppet = settings.NewAppserviceSecrets()
	}
	if err := next.Validate(); err != nil {
		return err
	}
	if _, err := m.settings.Update(func(cur *settings.Settings) error { *cur = next; return nil }); err != nil {
		return err
	}
	s = next

	// Containers and Honeycomb's database.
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

	// Synapse's database.
	log("Emptying Honeycomb's Synapse database")
	if err := m.psqlOn(ctx, s, "postgres", fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE);
CREATE DATABASE %s OWNER %s ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C' TEMPLATE template0;`,
		render.PostgresDatabase, render.PostgresDatabase, render.PostgresUser)); err != nil {
		return err
	}
	switch syn.Database.Kind {
	case "postgres":
		if err := m.copyDatabase(ctx, s, plan.network, syn.Database, "synapse", render.PostgresDatabase, "", plan.DBBytes, log); err != nil {
			return err
		}
	case "sqlite":
		if err := m.portSQLite(ctx, s, log); err != nil {
			return err
		}
	}

	// Signing key and media.
	synDir := m.paths.local("synapse")
	if err := os.MkdirAll(filepath.Join(synDir, "media_store"), 0o750); err != nil {
		return err
	}
	key, err := os.ReadFile(m.importDir("signing.key"))
	if err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(filepath.Join(synDir, "signing.key"), key, 0o600); err != nil {
		return err
	}
	log("Copied the signing key (%s)", plan.SigningKey)
	if plan.MediaError == "" {
		if err := m.copyMedia(ctx, s, plan.mounts, syn.MediaPath, plan.MediaBytes, log); err != nil {
			return err
		}
	}

	// Synapse's own settings that Honeycomb has no form for.
	if len(syn.Carried) > 0 {
		if err := m.writeOverrides("synapse", yamlx.Overrides{Set: syn.Carried}); err != nil {
			return err
		}
		log("Kept %d of your Synapse settings in the Advanced view: %s", len(syn.CarriedKeys), strings.Join(syn.CarriedKeys, ", "))
	}

	// Bridges: images, databases and settings, before Synapse loads their
	// registrations.
	for _, ib := range plan.Bridges {
		if err := m.importBridge(ctx, s, ib, log); err != nil {
			return fmt.Errorf("bridge %s: %w", ib.ID, err)
		}
	}

	// Start Synapse on the imported data. A big jump in Synapse versions
	// can take a while to update the database.
	cfg, _, err := m.Effective("synapse", s)
	if err != nil {
		return err
	}
	log("Writing Synapse configuration")
	if err := m.writeSynapseFiles(s, cfg); err != nil {
		return err
	}
	if res := m.check(ctx, "synapse", s, cfg); !res.OK {
		return fmt.Errorf("the imported Synapse config failed validation: %s. Fix it in the old homeserver.yaml, or leave the key out, and run the import again", strings.Join(res.Errors, "; "))
	}
	if _, err := m.ensureContainer(ctx, m.spec("synapse", s, hashBytes(cfg)), log); err != nil {
		return err
	}
	saved := m.HealthTimeout
	m.HealthTimeout = max(saved, 30*time.Minute)
	err = m.waitHealthy(ctx, containerName("synapse"), log)
	m.HealthTimeout = saved
	if err != nil {
		return m.withLogs(ctx, "synapse", err)
	}
	if _, err := m.settings.Update(func(cur *settings.Settings) error { cur.SetupComplete = true; return nil }); err != nil {
		return err
	}
	log("Synapse is running with your old server's data")

	failed := 0
	for _, ib := range plan.Bridges {
		svc := BridgeService(ib.ID)
		bcfg, _, err := m.Effective(svc, s)
		if err == nil {
			err = m.writeBridgeFiles(svc, s, bcfg)
		}
		if err == nil {
			_, err = m.ensureContainer(ctx, m.bridgeSpec(svc, s, hashBytes(bcfg)), log)
		}
		if err == nil {
			err = m.waitHealthy(ctx, containerName(svc), log)
		}
		if err != nil {
			failed++
			log("Warning: the %s bridge didn't start: %v", ib.ID, m.withLogs(ctx, svc, err))
			continue
		}
		log("The %s bridge is running with its %d login(s)", ib.ID, ib.Logins)
	}
	if err := m.ConnectSelf(ctx); err != nil {
		log("Warning: Honeycomb couldn't join the %s network (%v)", Network, err)
	}
	if failed > 0 {
		log("Imported, but %d bridge(s) didn't start. Check them on the Bridges page.", failed)
	} else {
		log("Imported. Point your reverse proxy at Honeycomb (see Proxy & checks), then check the server from a client.")
	}
	if len(old) > 0 {
		log("The old containers are stopped, not removed. Turn off their autostart so they don't come back after a reboot.")
	}
	return nil
}

// psqlOn runs SQL as Honeycomb's admin role on any of its databases.
func (m *Manager) psqlOn(ctx context.Context, s settings.Settings, db, sql string) error {
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Network:    Network,
		Entrypoint: []string{"sh", "-c", `printf '%s\n' "$SQL" | psql -X -v ON_ERROR_STOP=1 -q -h ` + render.PostgresContainer + ` -U ` + render.PostgresUser + ` -d "$DB"`},
		Env:        []string{"PGPASSWORD=" + s.Postgres.Password, "SQL=" + sql, "DB=" + db},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "psql"},
	}, 5*time.Minute)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("database command failed: %s", lastErrorLine(out))
	}
	return nil
}

// copyDatabase dumps an old PostgreSQL database into the import folder and
// restores it into one of Honeycomb's, owned by role (or the admin role).
func (m *Manager) copyDatabase(ctx context.Context, s settings.Settings, network string, from importer.Database, name, to, role string, size int64, log func(string, ...any)) error {
	if network == "" {
		network = Network
	}
	dump := name + ".dump"
	log("Copying the %s database (%s)", name, humanBytes(size))
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Network:    network,
		Entrypoint: []string{"sh", "-c", `pg_dump -Fc --no-owner --no-acl -f /to/"$DUMP" "$PGURI"`},
		Env:        append(pgEnv(from), "DUMP="+dump),
		Binds:      []string{m.paths.host("import") + ":/to"},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: importLabel},
	}, 6*time.Hour)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("dumping the old %s database failed: %s", name, lastErrorLine(out))
	}
	roleArg := ""
	if role != "" {
		roleArg = "--role=" + role
	}
	code, out, err = m.runOnce(ctx, docker.ContainerSpec{
		Image:   s.Postgres.Image,
		Network: Network,
		Entrypoint: []string{"sh", "-c", `pg_restore --no-owner --no-acl ` + roleArg + ` -j 4 -h ` + render.PostgresContainer +
			` -U ` + render.PostgresUser + ` -d "$DB" /from/"$DUMP" 2>&1 | grep 'error:' | grep -v 'errors ignored on restore'; exit 0`},
		Env:    []string{"PGPASSWORD=" + s.Postgres.Password, "DB=" + to, "DUMP=" + dump},
		Binds:  []string{m.paths.host("import") + ":/from:ro"},
		Labels: map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: importLabel},
	}, 6*time.Hour)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("restoring the %s database failed: %s", name, lastErrorLine(out))
	}
	if bad := restoreErrors(out); len(bad) > 0 {
		return fmt.Errorf("restoring the %s database failed: %s", name, strings.Join(bad, "; "))
	}
	os.Remove(m.importDir(dump))
	return nil
}

// restoreErrors picks the pg_restore errors that matter. Ownership and
// comments on the public schema and extensions don't: Honeycomb's roles own
// everything after the restore anyway.
func restoreErrors(out string) []string {
	var bad []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || !strings.Contains(l, "error:") {
			continue
		}
		benign := false
		for _, b := range []string{"must be owner of", "already exists", "COMMENT ON EXTENSION", "comment on extension"} {
			if strings.Contains(l, b) {
				benign = true
			}
		}
		if !benign {
			bad = append(bad, l)
		}
	}
	if len(bad) > 3 {
		bad = append(bad[:3], fmt.Sprintf("and %d more", len(bad)-3))
	}
	return bad
}

// portSQLite moves Synapse's SQLite database into PostgreSQL with Synapse's
// own synapse_port_db.
func (m *Manager) portSQLite(ctx context.Context, s settings.Settings, log func(string, ...any)) error {
	log("Moving Synapse's SQLite database to PostgreSQL (this can take a long time on a big server)")
	// synapse_port_db loads a whole homeserver config; this is the least
	// that passes, pointed at Honeycomb's database.
	pgcfg := map[string]any{
		"server_name":      s.ServerName,
		"report_stats":     false,
		"signing_key_path": "/import/signing.key",
		"media_store_path": "/tmp/media",
		"database": map[string]any{
			"name": "psycopg2",
			"args": map[string]any{
				"user": render.PostgresUser, "password": s.Postgres.Password, "dbname": render.PostgresDatabase,
				"host": render.PostgresContainer, "port": 5432, "cp_min": 1, "cp_max": 5,
			},
		},
	}
	data, err := yamlx.Marshal(pgcfg)
	if err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(m.importDir("port.yaml"), data, 0o644); err != nil {
		return err
	}
	_ = os.Chmod(m.importDir(), 0o755)
	_ = os.Chmod(m.importDir("homeserver.db"), 0o644)
	_ = os.Chmod(m.importDir("signing.key"), 0o644)
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Synapse.Image,
		Network:    Network,
		Entrypoint: []string{"synapse_port_db"},
		Cmd:        []string{"--sqlite-database", "/import/homeserver.db", "--postgres-config", "/import/port.yaml"},
		Binds:      []string{m.paths.host("import") + ":/import"},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: importLabel},
	}, 12*time.Hour)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("synapse_port_db failed: %s", lastErrorLine(out))
	}
	return nil
}

// copyMedia copies the old media store into Honeycomb's and hands it to the
// service user.
func (m *Manager) copyMedia(ctx context.Context, s settings.Settings, ms []mount, p string, size int64, log func(string, ...any)) error {
	hp, ok := hostPath(ms, p)
	if !ok {
		return fmt.Errorf("the media folder %s isn't mounted", p)
	}
	log("Copying uploaded files and avatars (%s)", humanBytes(size))
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Entrypoint: []string{"sh", "-c", fmt.Sprintf("cp -a /from/. /to/ && chown -R %d:%d /to", s.Host.UID, s.Host.GID)},
		Binds:      []string{hp + ":/from:ro", m.paths.host("synapse", "media_store") + ":/to"},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: importLabel},
	}, 24*time.Hour)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("copying media failed: %s", lastErrorLine(out))
	}
	return nil
}

// importBridge prepares one bridge: image, example config, database and
// the old settings as overrides. Synapse and the container come later.
func (m *Manager) importBridge(ctx context.Context, s settings.Settings, ib ImportBridge, log func(string, ...any)) error {
	svc := BridgeService(ib.ID)
	b, t, err := bridgeOf(svc, s)
	if err != nil {
		return err
	}
	image := bridgeImage(b, t)
	if err := m.ensureImage(ctx, image, log); err != nil {
		return err
	}
	if err := m.generateExample(ctx, t, image, log); err != nil {
		return err
	}
	if err := os.MkdirAll(m.bridgeDir(ib.ID), 0o750); err != nil {
		return err
	}
	o := yamlx.Overrides{Set: map[string]any{}}
	for k, v := range ib.Bridge.Carried {
		o.Set[k] = v
	}
	if err := m.psqlOn(ctx, s, render.PostgresDatabase, dropBridgeDatabaseSQL(ib.ID)); err != nil {
		return err
	}
	if err := m.psql(ctx, s, bridgeDatabaseSQL(b)); err != nil {
		return err
	}
	switch ib.Bridge.Database.Kind {
	case "postgres":
		if err := m.copyDatabase(ctx, s, ib.network, ib.Bridge.Database, ib.ID, bridges.DatabaseName(ib.ID), bridges.DatabaseUser(ib.ID), ib.DBBytes, log); err != nil {
			return err
		}
	case "sqlite":
		// The bridge keeps SQLite; the file moves next to its config.
		log("Copying the %s bridge's SQLite database", ib.ID)
		staged := m.importDir("bridge-" + safeName(ib.Bridge.Registration.ID) + "-bridge.db")
		data, err := os.ReadFile(staged)
		if err != nil {
			return err
		}
		if err := settings.WriteFileAtomic(filepath.Join(m.bridgeDir(ib.ID), "imported.db"), data, 0o600); err != nil {
			return err
		}
		os.Remove(filepath.Join(m.bridgeDir(ib.ID), "imported.db-wal"))
		if wal, err := os.ReadFile(staged + "-wal"); err == nil {
			if err := settings.WriteFileAtomic(filepath.Join(m.bridgeDir(ib.ID), "imported.db-wal"), wal, 0o600); err != nil {
				return err
			}
		}
		o.Set["database"] = map[string]any{"type": "sqlite3-fk-wal", "uri": "file:/data/imported.db?_txlock=immediate"}
	}
	if err := m.writeOverrides(svc, o); err != nil {
		return err
	}
	log("Prepared the %s bridge (%s, keeping %s… as its users)", ib.ID, t.Title, strings.TrimSuffix(ib.Bridge.UsernameTemplate, "{{.}}"))
	return nil
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
