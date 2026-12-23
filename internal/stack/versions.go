package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
)

// Bridge versions. A bridge follows mautrix's newest release unless it's
// pinned. Honeycomb asks mautrix's registry what there is every few hours, and
// moves the bridges that follow once a day, an hour after the backup.

// Registry is where bridge images come from, so tests can fake it.
type Registry interface {
	Tags(ctx context.Context, repo, after string) ([]string, error)
	Digest(ctx context.Context, repo, tag string) (string, error)
}

// UpdateChecks is false when HONEYCOMB_UPDATE_CHECK=off. Honeycomb then never
// asks what's new, and bridges only move when someone says so.
func UpdateChecks() bool { return os.Getenv("HONEYCOMB_UPDATE_CHECK") != "off" }

// shownVersions is how many of a bridge's versions there are to pin.
const shownVersions = 12

type versionCache struct {
	mu      sync.Mutex
	images  map[string][]string // bridge type → its images, newest first
	checked time.Time
	err     string
}

// CheckVersions asks the registry for every bridge's versions. What it
// couldn't get stays as it was.
func (m *Manager) CheckVersions(ctx context.Context) error {
	if !UpdateChecks() {
		return errors.New("checking for new versions is turned off (HONEYCOMB_UPDATE_CHECK=off)")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	found := make([][]string, len(bridges.Catalog))
	errs := make([]error, len(bridges.Catalog))
	var wg sync.WaitGroup
	for i, t := range bridges.Catalog {
		wg.Go(func() { found[i], errs[i] = m.listImages(ctx, t) })
	}
	wg.Wait()

	var failed []string
	var first error
	c := &m.versions
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.images == nil {
		c.images = map[string][]string{}
	}
	for i, t := range bridges.Catalog {
		if errs[i] != nil {
			failed = append(failed, t.Title)
			if first == nil {
				first = errs[i]
			}
			continue
		}
		c.images[t.ID] = found[i]
	}
	c.checked, c.err = time.Now(), ""
	if first != nil {
		first = fmt.Errorf("couldn't check for new versions of %s: %w", strings.Join(failed, ", "), first)
		c.err = first.Error()
	}
	return first
}

func (m *Manager) listImages(ctx context.Context, t bridges.Type) ([]string, error) {
	if t.Releases == bridges.Unreleased {
		digest, err := m.Registry.Digest(ctx, t.Repo(), "latest")
		if err != nil {
			return nil, err
		}
		image, ok := t.ImageFor(digest)
		if !ok {
			return nil, fmt.Errorf("unexpected digest %q", digest)
		}
		return []string{image}, nil
	}
	tags, err := m.Registry.Tags(ctx, t.Repo(), t.TagPrefix()+"v")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, tg := range tags {
		if image := t.Repo() + ":" + tg; t.VersionID(image) != "" {
			out = append(out, image)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the registry lists no versions")
	}
	slices.SortFunc(out, func(a, b string) int { return compareTags(tag(b), tag(a)) })
	return out, nil
}

// VersionStatus says when Honeycomb last looked for new bridge versions.
type VersionStatus struct {
	On      bool      `json:"on"`
	Checked time.Time `json:"checked,omitzero"`
	Error   string    `json:"error,omitempty"`
	// Hour is when bridges that follow the newest version move to it.
	Hour int `json:"hour"`
}

func (m *Manager) VersionStatus() VersionStatus {
	c := &m.versions
	c.mu.Lock()
	defer c.mu.Unlock()
	return VersionStatus{On: UpdateChecks(), Checked: c.checked, Error: c.err, Hour: autoUpdateHour(m.settings.Get())}
}

// bridgeImages lists a bridge type's images, newest first. The version this
// Honeycomb was tested with is always there, so there's one to run offline.
func (m *Manager) bridgeImages(t bridges.Type) []string {
	c := &m.versions
	c.mu.Lock()
	out := slices.Clone(c.images[t.ID])
	c.mu.Unlock()
	if t.Releases == bridges.Unreleased && len(out) > 0 {
		return out
	}
	if !slices.Contains(out, t.Image) {
		out = append(out, t.Image)
		slices.SortFunc(out, func(a, b string) int { return compareTags(tag(b), tag(a)) })
	}
	return out
}

func (m *Manager) latestImage(t bridges.Type) string { return m.bridgeImages(t)[0] }

// BridgeVersions lists the versions of a bridge type people can pin.
func (m *Manager) BridgeVersions(t bridges.Type) []string {
	out := []string{}
	for _, image := range m.bridgeImages(t) {
		if id := t.VersionID(image); id != "" && len(out) < shownVersions {
			out = append(out, id)
		}
	}
	return out
}

// bridgeState compares a bridge's image with the newest one known. It returns
// that image too, which is the bridge's own when Honeycomb has yet to hear of
// it (just after starting, or offline).
func bridgeState(b settings.Bridge, t bridges.Type, latest string) (state, newest string) {
	cur := bridgeImage(b, t)
	switch {
	case cur == latest:
		state = "current"
	case cur != t.Image && t.VersionID(cur) == "":
		return "custom", latest
	case t.Releases == bridges.Unreleased:
		// Builds have no order. Only a digest from the registry is news.
		state = "current"
		if t.VersionID(latest) != "" {
			state = "available"
		} else {
			latest = cur
		}
	case compareTags(tag(cur), tag(latest)) < 0:
		state = "available"
	default:
		state, latest = "current", cur
	}
	if b.Pinned {
		state = "pinned"
	}
	return state, latest
}

// pickImage returns the image for a version chosen in the UI. Empty means the
// newest.
func (m *Manager) pickImage(t bridges.Type, version string) (string, error) {
	if version == "" {
		return m.latestImage(t), nil
	}
	image, ok := t.ImageFor(version)
	if !ok {
		return "", fmt.Errorf("%q isn't a version of the %s bridge", version, t.Title)
	}
	return image, nil
}

// SetBridgeVersion pins a bridge to a version, or with an empty one makes it
// follow the newest again. It moves the bridge there now, after a backup.
func (m *Manager) SetBridgeVersion(ctx context.Context, id, version string, log func(string, ...any)) error {
	s := m.settings.Get()
	b, t, err := bridgeOf(BridgeService(id), s)
	if err != nil {
		return err
	}
	image, err := m.pickImage(t, version)
	if err != nil {
		return err
	}
	if version == "" {
		// Don't go back when the running version is newer than any known.
		if state, newest := bridgeState(b, t, image); state != "custom" {
			image = newest
		}
	}
	pinned := version != ""
	if cur := bridgeImage(b, t); cur != image {
		log("Backing up first, so this can be undone")
		bk, err := m.Backup(ctx, beforeChange+"changing "+id+"'s version", false, log)
		if err != nil {
			return fmt.Errorf("the backup failed, so nothing was changed: %w", err)
		}
		log("Moving %s: %s → %s", id, versionLabel(cur), versionLabel(image))
		if err := m.updateBridgeImage(ctx, id, image, log); err != nil {
			hint := ""
			if version != "" && compareTags(tag(image), tag(cur)) < 0 {
				hint = " An older version often can't read the database once a newer one has changed it."
			}
			return fmt.Errorf("%w.%s The backup %s holds everything from before", err, hint, bk.Name)
		}
	}
	if _, err := m.settings.Update(func(cur *settings.Settings) error {
		if cb, ok := cur.Bridge(id); ok {
			cb.Pinned = pinned
		}
		return nil
	}); err != nil {
		return err
	}
	if pinned {
		log("%s stays on %s until you change it", id, versionLabel(image))
	} else {
		log("%s follows the newest version", id)
	}
	return nil
}

// --- Automatic updates ----------------------------------------------------------

// autoUpdateHour is an hour after the backup's, so the full backup goes first.
func autoUpdateHour(s settings.Settings) int { return (s.Backup.Hour + 1) % 24 }

// AutoUpdateDue says whether it's time for the daily look at the bridges. Like
// backups, a missed one only starts within a few hours, so a bridge doesn't
// restart in the middle of the day.
func AutoUpdateDue(s settings.Settings, now time.Time) bool {
	if !s.SetupComplete || !UpdateChecks() || len(s.EnabledBridges()) == 0 {
		return false
	}
	// Broken backups need fixing first, and the one before an update would
	// hide the error.
	if s.Backup.Schedule != "off" && s.Backup.Schedule != "" && s.Backup.LastError != "" {
		return false
	}
	slot := time.Date(now.Year(), now.Month(), now.Day(), autoUpdateHour(s), 0, 0, 0, now.Location())
	if slot.After(now) {
		slot = slot.AddDate(0, 0, -1)
	}
	if now.Sub(slot) >= backupWindow*time.Hour {
		return false
	}
	last, err := time.Parse(time.RFC3339, s.BridgesChecked)
	return err != nil || last.Before(slot)
}

// AutoUpdates lists the bridges that would move to a newer version by
// themselves: running, not pinned, and not a version that already failed here.
func (m *Manager) AutoUpdates() []ImageUpdate {
	s := m.settings.Get()
	var out []ImageUpdate
	for _, u := range m.Updates() {
		id, ok := bridgeID(u.Service)
		if !ok || u.State != "available" || !u.Enabled {
			continue
		}
		if b, _ := s.Bridge(id); b.FailedImage != u.Latest {
			out = append(out, u)
		}
	}
	return out
}

// AutoUpdateChecked records that today's look at the bridges is done.
func (m *Manager) AutoUpdateChecked() error {
	_, err := m.settings.Update(func(cur *settings.Settings) error {
		cur.BridgesChecked = time.Now().Format(time.RFC3339)
		return nil
	})
	return err
}

// AutoUpdate moves the bridges that follow the newest version to it. One that
// doesn't start goes back, and the others still get their turn.
func (m *Manager) AutoUpdate(ctx context.Context, log func(string, ...any)) error {
	todo := m.AutoUpdates()
	if len(todo) == 0 {
		log("Every bridge is up to date")
		return nil
	}
	return m.runUpdates(ctx, todo, true, log)
}

func versionLabel(image string) string { return imageVersion(image) }
