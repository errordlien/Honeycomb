package stack

import (
	"context"
	"encoding/json"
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
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/seal"
	"github.com/errordlien/honeycomb/internal/settings"
)

// Backups. Each backup is a folder named honeycomb-YYYYMMDD-HHMMSS holding
//
//	postgres/<database>.dump   every database, from pg_dump -Fc
//	data.tar.gz                the data folder: settings and secrets, the
//	                           signing key, every config, overrides and history
//	media.tar                  uploaded files, when chosen
//	store.tar                  what apps such as Swarm keep for people
//	swarm.tar                  what the assistant keeps, when it has been on
//	manifest.json              what's inside
//
// With a backup password, everything but the manifest is encrypted and ends
// in .age (see package seal).
//
// The backup folder is on the host and Honeycomb's own container can't see
// it, so throwaway containers do the writing, listing and pruning.

const backupPrefix = "honeycomb-"

var backupNameRe = regexp.MustCompile(`^honeycomb-\d{8}-\d{6}$`)

// BackupInfo is one backup, as the Backups page lists it.
type BackupInfo struct {
	Name       string   `json:"name"`
	Time       string   `json:"time"`
	Version    string   `json:"version"`
	ServerName string   `json:"serverName"`
	Databases  []string `json:"databases"`
	Media      bool     `json:"media"`
	Bytes      int64    `json:"bytes"`
	Reason     string   `json:"reason"`
	Encrypted  bool     `json:"encrypted"`
}

// Version is Honeycomb's version, written into backups.
var Version = "dev"

// BackupFolder is the host folder backups go to.
func (m *Manager) BackupFolder(s settings.Settings) string {
	if s.Backup.Folder != "" {
		return s.Backup.Folder
	}
	return m.paths.host("backups")
}

// databases lists Honeycomb's databases with the role that owns each.
func databases(s settings.Settings) [][2]string {
	dbs := [][2]string{{render.PostgresDatabase, render.PostgresUser}}
	if s.Auth.Enabled || s.Auth.Secrets.DBPassword != "" {
		dbs = append(dbs, [2]string{render.MASDatabase, render.MASUser})
	}
	for _, b := range s.Bridges {
		dbs = append(dbs, [2]string{bridges.DatabaseName(b.ID), bridges.DatabaseUser(b.ID)})
	}
	return dbs
}

// Backup makes a backup now. Uploads are included when the settings say so,
// and what apps keep always, unless media is false.
func (m *Manager) Backup(ctx context.Context, reason string, media bool, log func(string, ...any)) (BackupInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.backup(ctx, reason, media, log)
}

func (m *Manager) backup(ctx context.Context, reason string, media bool, log func(string, ...any)) (info BackupInfo, err error) {
	s := m.settings.Get()
	defer func() {
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		m.settings.Update(func(cur *settings.Settings) error {
			cur.Backup.LastRun = time.Now().Format(time.RFC3339)
			cur.Backup.LastError = msg
			return nil
		})
	}()
	if !s.SetupComplete {
		return info, errors.New("there's nothing to back up until Honeycomb is installed")
	}
	store := media && m.AppFiles != nil
	media = media && s.Backup.Media
	now := time.Now()
	info = BackupInfo{
		Name:       backupPrefix + now.Format("20060102-150405"),
		Time:       now.Format(time.RFC3339),
		Version:    Version,
		ServerName: s.ServerName,
		Media:      media,
		Reason:     reason,
		Encrypted:  s.Backup.Password != "",
	}
	var dbs []string
	for _, d := range databases(s) {
		dbs = append(dbs, d[0])
	}
	info.Databases = dbs
	manifest, _ := json.Marshal(info)

	if info.Encrypted {
		if err := m.installSealer(); err != nil {
			return info, err
		}
	}
	if store {
		// People's apps go on writing meanwhile, so it's copied from links to
		// how the files are now.
		copied := m.paths.local("store-copy")
		defer os.RemoveAll(copied)
		if err := m.AppFiles.Snapshot(copied); err != nil {
			return info, fmt.Errorf("couldn't copy what apps keep here: %w", err)
		}
	}
	swarm, err := m.copySwarm()
	defer os.RemoveAll(m.swarmCopy())
	if err != nil {
		return info, fmt.Errorf("couldn't copy what Swarm keeps: %w", err)
	}
	folder := m.BackupFolder(s)
	log("Backing up to %s/%s", folder, info.Name)
	if media {
		log("Including uploaded files; this can take a while")
	}
	// Everything that can be rebuilt (or is the backups themselves) stays out.
	excludes := []string{"./postgres", "./synapse/media_store", "./import", "./bridges/.examples", "./backups", "./store", "./store-copy", "./swarm", "./swarm-copy", "./swarm-keys.json", "./sessions.json", "./setup-token", "./tools", "./sandbox", "./windows", "./browsers", "./synapse/homeserver.pid",
		// Live sessions and message keys. An old copy would clash with the
		// real one, so people make a new API key after a restore.
		"./ai",
		// The same goes for WeChat's session, which is also open databases that
		// a copy would tear. People scan a new QR code after a restore.
		"./bridges/*/" + bridges.WeChatDir}
	var ex []string
	for _, e := range excludes {
		ex = append(ex, "'--exclude="+e+"'")
	}
	// Only the owner may read backups; they hold every secret there is.
	// That goes for the ones older versions left readable too.
	script := `set -e
umask 077
chmod go-rwx /backup/honeycomb-[0-9]*-[0-9]* 2>/dev/null || true
# put <file> <command…>: writes the command's output, encrypted if asked.
put() {
  out=$1; shift
  if [ -n "$` + seal.PasswordEnv + `" ]; then /data/tools/honeycomb seal "$out.age" "$@"; else "$@" > "$out"; fi
}
d=/backup/"$NAME".partial
rm -rf "$d"; mkdir -p "$d/postgres"
for db in $DBS; do
  echo "dumping $db"
  put "$d/postgres/$db.dump" pg_dump -Fc -h ` + render.PostgresContainer + ` -U ` + render.PostgresUser + ` "$db"
done
echo "packing the data folder"
put "$d/data.tar.gz" tar -C /data -czf - ` + strings.Join(ex, " ") + ` .
if [ "$MEDIA" = 1 ] && [ -d /data/synapse/media_store ]; then
  echo "packing uploads"
  put "$d/media.tar" tar -C /data/synapse -cf - media_store
fi
if [ "$STORE" = 1 ]; then
  echo "packing app storage"
  put "$d/store.tar" tar -C /data/store-copy -cf - .
fi
if [ "$SWARM" = 1 ]; then
  echo "packing the assistant"
  put "$d/swarm.tar" tar -C /data/swarm-copy -cf - .
fi
printf '%s' "$MANIFEST" > "$d/manifest.json"
chown -R "$OWNER" "$d"
mv "$d" /backup/"$NAME"
du -sk /backup/"$NAME" | cut -f1`
	mediaFlag := "0"
	if media {
		mediaFlag = "1"
	}
	storeFlag := "0"
	if store {
		storeFlag = "1"
	}
	swarmFlag := "0"
	if swarm {
		swarmFlag = "1"
	}
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Network:    Network,
		Entrypoint: []string{"sh", "-c", script},
		Env: []string{
			"PGPASSWORD=" + s.Postgres.Password, "NAME=" + info.Name, "DBS=" + strings.Join(dbs, " "),
			"MEDIA=" + mediaFlag, "STORE=" + storeFlag, "SWARM=" + swarmFlag, "MANIFEST=" + string(manifest),
			seal.PasswordEnv + "=" + s.Backup.Password,
			fmt.Sprintf("OWNER=%d:%d", s.Host.UID, s.Host.GID),
		},
		Binds:  []string{m.paths.host() + ":/data:ro", folder + ":/backup"},
		Labels: map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "backup"},
	}, 24*time.Hour)
	if err != nil {
		return info, err
	}
	if code != 0 {
		return info, fmt.Errorf("the backup failed: %s", lastErrorLine(out))
	}
	kb, _ := strconv.ParseInt(strings.TrimSpace(lastLine(out)), 10, 64)
	info.Bytes = kb * 1024
	log("Backed up %s (%s)", info.Name, humanBytes(info.Bytes))
	if err := m.prune(ctx, s, folder, log); err != nil {
		log("Warning: couldn't delete old backups: %v", err)
	}
	return info, nil
}

// installSealer puts a copy of this binary where the backup containers find
// it, at /data/tools/honeycomb.
func (m *Manager) installSealer() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(m.paths.local("tools", "honeycomb"), data, 0o700); err != nil {
		return fmt.Errorf("preparing the encryption: %w", err)
	}
	return nil
}

// Backups made before a version change have a reason that starts like this.
const beforeChange = "before "

// keepBeforeChange is how many of those to keep. They have no uploads and
// bridges can move every night, so they don't count towards the number people
// chose: they'd push out the full backups.
const keepBeforeChange = 3

// oldBackups returns the names to delete from a list that's newest first.
func oldBackups(list []BackupInfo, keep int) []string {
	var old []string
	left := map[bool]int{false: keep, true: keepBeforeChange}
	for _, b := range list {
		change := strings.HasPrefix(b.Reason, beforeChange)
		if left[change]--; left[change] < 0 {
			old = append(old, b.Name)
		}
	}
	return old
}

// prune deletes the oldest backups beyond the number to keep.
func (m *Manager) prune(ctx context.Context, s settings.Settings, folder string, log func(string, ...any)) error {
	list, err := m.listBackups(ctx, s, folder)
	if err != nil {
		return err
	}
	old := oldBackups(list, max(s.Backup.Keep, 1))
	if len(old) == 0 {
		return nil
	}
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Entrypoint: []string{"sh", "-c", `for n in $OLD; do rm -rf "/backup/$n"; done; rm -rf /backup/*.partial`},
		Env:        []string{"OLD=" + strings.Join(old, " ")},
		Binds:      []string{folder + ":/backup"},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "backup"},
	}, 10*time.Minute)
	if err != nil {
		return err
	}
	if code != 0 {
		return errors.New(lastErrorLine(out))
	}
	log("Deleted %d old backup(s)", len(old))
	return nil
}

// Backups lists the backups in the configured folder, newest first.
func (m *Manager) Backups(ctx context.Context) ([]BackupInfo, error) {
	s := m.settings.Get()
	return m.listBackups(ctx, s, m.BackupFolder(s))
}

// BackupsIn lists the backups in any host folder, for restoring.
func (m *Manager) BackupsIn(ctx context.Context, folder string) ([]BackupInfo, error) {
	if !filepath.IsAbs(folder) {
		return nil, errors.New("the folder must be a full path on this machine, like /mnt/user/backups/honeycomb")
	}
	return m.listBackups(ctx, m.settings.Get(), folder)
}

func (m *Manager) listBackups(ctx context.Context, s settings.Settings, folder string) ([]BackupInfo, error) {
	if err := m.ensureImage(ctx, s.Postgres.Image, func(string, ...any) {}); err != nil {
		return nil, err
	}
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image: s.Postgres.Image,
		Entrypoint: []string{"sh", "-c", `cd /backup 2>/dev/null || exit 0
for d in honeycomb-*; do
  [ -f "$d/manifest.json" ] || continue
  printf 'B %s %s ' "$d" "$(du -sk "$d" | cut -f1)"; cat "$d/manifest.json"; echo
done`},
		Binds:  []string{folder + ":/backup:ro"},
		Labels: map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "backup"},
	}, 10*time.Minute)
	if err != nil {
		if strings.Contains(err.Error(), "bind source path does not exist") || strings.Contains(err.Error(), "no such file") {
			return []BackupInfo{}, nil
		}
		return nil, err
	}
	if code != 0 {
		return nil, errors.New(lastErrorLine(out))
	}
	out2 := parseBackupList(out)
	return out2, nil
}

func parseBackupList(out string) []BackupInfo {
	list := []BackupInfo{}
	for _, l := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(l), "B ")
		if !ok {
			continue
		}
		f := strings.SplitN(rest, " ", 3)
		if len(f) < 3 || !backupNameRe.MatchString(f[0]) {
			continue
		}
		var b BackupInfo
		if json.Unmarshal([]byte(f[2]), &b) != nil {
			continue
		}
		b.Name = f[0]
		kb, _ := strconv.ParseInt(f[1], 10, 64)
		b.Bytes = kb * 1024
		list = append(list, b)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name > list[j].Name })
	return list
}

// BackupDue reports whether a scheduled backup should run now.
// backupWindow is how many hours after the chosen hour a missed backup
// (Honeycomb was down, or busy) still starts.
const backupWindow = 4

func BackupDue(b settings.Backup, now time.Time) bool {
	if b.Schedule == "off" || b.Schedule == "" {
		return false
	}
	// The most recent scheduled time at or before now.
	slot := time.Date(now.Year(), now.Month(), now.Day(), b.Hour, 0, 0, 0, now.Location())
	if slot.After(now) {
		slot = slot.AddDate(0, 0, -1)
	}
	// Only in the few hours from the chosen one, so a backup never starts
	// in the middle of someone's afternoon (for example right after setup).
	if now.Sub(slot) >= backupWindow*time.Hour {
		return false
	}
	if b.Schedule == "weekly" && slot.Weekday() != time.Sunday {
		return false
	}
	last, err := time.Parse(time.RFC3339, b.LastRun)
	if err != nil || last.Before(slot) {
		return true
	}
	// This slot already ran. After a failure, try again once an hour.
	return b.LastError != "" && now.Sub(last) >= time.Hour
}

// --- Restore -------------------------------------------------------------------

// Restore puts a backup from folder into a Honeycomb that isn't set up yet,
// and starts everything. password opens an encrypted backup.
func (m *Manager) Restore(ctx context.Context, folder, name, password string, log func(string, ...any)) error {
	if !backupNameRe.MatchString(name) {
		return fmt.Errorf("%q isn't a Honeycomb backup", name)
	}
	cur := m.settings.Get()
	if cur.SetupComplete {
		return errors.New("Honeycomb is already installed. Restore into a fresh Honeycomb, with an empty data folder")
	}
	list, err := m.BackupsIn(ctx, folder)
	if err != nil {
		return err
	}
	var info *BackupInfo
	for i := range list {
		if list[i].Name == name {
			info = &list[i]
		}
	}
	if info == nil {
		return fmt.Errorf("there's no backup called %s in %s", name, folder)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	log("Restoring %s (%s, from Honeycomb %s)", name, info.ServerName, info.Version)

	if info.Encrypted {
		if password == "" {
			return errors.New("this backup is encrypted; enter its backup password")
		}
		if err := m.installSealer(); err != nil {
			return err
		}
		// Read one file through before anything here changes.
		log("Checking the backup password")
		code, out, err := m.runOnce(ctx, docker.ContainerSpec{
			Image:      cur.Postgres.Image,
			Entrypoint: []string{"sh", "-c", `/data/tools/honeycomb open /backup/"$NAME"/data.tar.gz.age sh -c 'cat >/dev/null'`},
			Env:        []string{"NAME=" + name, seal.PasswordEnv + "=" + password},
			Binds:      []string{m.paths.host() + ":/data:ro", folder + ":/backup:ro"},
			Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "backup"},
		}, time.Hour)
		if err != nil {
			return err
		}
		if code != 0 {
			return errors.New(strings.TrimPrefix(lastErrorLine(out), "honeycomb: error: "))
		}
	} else {
		password = ""
	}

	// A half-finished install could have left a database with other passwords.
	m.removeContainer(ctx, "postgres", log)
	if err := os.RemoveAll(m.paths.local("postgres")); err != nil {
		return err
	}

	log("Unpacking settings, secrets, the signing key and configs")
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image: cur.Postgres.Image,
		Entrypoint: []string{"sh", "-c", `set -e
cd /backup/"$NAME"
# get <file> <command…>: feeds the file, decrypted if needed, to the command.
get() {
  in=$1; shift
  if [ -f "$in.age" ]; then /data/tools/honeycomb open "$in.age" "$@"; else "$@" < "$in"; fi
}
get data.tar.gz tar -C /data -xzf -
if [ -f media.tar ] || [ -f media.tar.age ]; then
  echo "unpacking uploads"; mkdir -p /data/synapse; get media.tar tar -C /data/synapse -xf -
fi
if [ -f store.tar ] || [ -f store.tar.age ]; then
  echo "unpacking app storage"; mkdir -p /data/store; get store.tar tar -C /data/store -xf -
fi
if [ -f swarm.tar ] || [ -f swarm.tar.age ]; then
  echo "unpacking the assistant"; mkdir -p /data/swarm; get swarm.tar tar -C /data/swarm -xf -
fi`},
		Env:    []string{"NAME=" + name, seal.PasswordEnv + "=" + password},
		Binds:  []string{m.paths.host() + ":/data", folder + ":/backup:ro"},
		Labels: map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "backup"},
	}, 24*time.Hour)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("unpacking the backup failed: %s", lastErrorLine(out))
	}
	if err := m.settings.Reload(); err != nil {
		return err
	}
	// The backup's settings say "installed"; they only become true once
	// everything is back, so a failed restore can be tried again.
	s, err := m.settings.Update(func(cur *settings.Settings) error { cur.SetupComplete = false; return nil })
	if err != nil {
		return err
	}
	if !info.Media {
		log("This backup has no uploads. Old pictures and files will be missing unless you copy synapse/media_store back yourself.")
	}

	// Databases.
	if err := m.docker.EnsureNetwork(ctx, Network); err != nil {
		return err
	}
	if err := m.ensureImage(ctx, s.Postgres.Image, log); err != nil {
		return err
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
	have := map[string]bool{}
	for _, d := range info.Databases {
		have[d] = true
	}
	for _, d := range databases(s) {
		db, role := d[0], d[1]
		if !have[db] {
			log("Warning: the backup has no %s database", db)
			continue
		}
		log("Restoring the %s database", db)
		switch {
		case db == render.PostgresDatabase:
			err = m.psqlOn(ctx, s, "postgres", fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE);
CREATE DATABASE %s OWNER %s ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C' TEMPLATE template0;`, db, db, role))
			role = ""
		case db == render.MASDatabase:
			err = m.psql(ctx, s, masDatabaseSQL(s, true))
		default:
			id := strings.TrimPrefix(db, "bridge_")
			b, _ := s.Bridge(id)
			err = m.psql(ctx, s, dropBridgeDatabaseSQL(id))
			if err == nil && b != nil {
				err = m.psql(ctx, s, bridgeDatabaseSQL(*b))
			}
		}
		if err != nil {
			return err
		}
		if err := m.restoreDump(ctx, s, folder, name, password, db, role); err != nil {
			return err
		}
	}

	// The bridges' default configs aren't in backups; the Advanced view
	// needs them.
	for _, b := range s.Bridges {
		if t, ok := bridges.Lookup(b.Type); ok {
			if err := m.generateExample(ctx, t, bridgeImage(b, t), log); err != nil {
				log("Warning: %s: %v", b.ID, err)
			}
		}
	}

	// Start everything as it was.
	setComplete := func(v bool) error {
		_, err := m.settings.Update(func(cur *settings.Settings) error { cur.SetupComplete = v; return nil })
		return err
	}
	if err := setComplete(true); err != nil {
		return err
	}
	m.mu.Unlock()
	err = m.Reconcile(ctx, log)
	m.mu.Lock()
	if err == nil {
		saved := m.HealthTimeout
		m.HealthTimeout = max(saved, 30*time.Minute)
		if err = m.waitHealthy(ctx, containerName("synapse"), log); err != nil {
			err = m.withLogs(ctx, "synapse", err)
		}
		m.HealthTimeout = saved
	}
	if err != nil {
		setComplete(false)
		return fmt.Errorf("%w. Sign in with the backup's admin password to try again", err)
	}
	log("Restored. Sign in with the admin password from when the backup was made.")
	return nil
}

func (m *Manager) restoreDump(ctx context.Context, s settings.Settings, folder, name, password, db, role string) error {
	roleArg := ""
	if role != "" {
		roleArg = "--role=" + role
	}
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:   s.Postgres.Image,
		Network: Network,
		Entrypoint: []string{"sh", "-c", `f=/backup/"$NAME"/postgres/"$DB".dump
restore='pg_restore --no-owner --no-acl ` + roleArg + ` -h ` + render.PostgresContainer + ` -U ` + render.PostgresUser + ` -d "$DB"'
# pg_restore also fails over harmless things, so its output decides.
if [ -f "$f.age" ]; then
  /data/tools/honeycomb open "$f.age" sh -c "$restore || true"
else
  sh -c "$restore -j 4 \"\$0\"" "$f"
fi 2>&1 | grep 'error:' | grep -v 'errors ignored on restore'; exit 0`},
		Env:    []string{"PGPASSWORD=" + s.Postgres.Password, "DB=" + db, "NAME=" + name, seal.PasswordEnv + "=" + password},
		Binds:  []string{m.paths.host() + ":/data:ro", folder + ":/backup:ro"},
		Labels: map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "backup"},
	}, 12*time.Hour)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("restoring %s failed: %s", db, lastErrorLine(out))
	}
	if bad := restoreErrors(out); len(bad) > 0 {
		return fmt.Errorf("restoring %s failed: %s", db, strings.Join(bad, "; "))
	}
	return nil
}
