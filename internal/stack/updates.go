package stack

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
)

// ImageUpdate is one service's image against the version this Honeycomb
// release was tested with.
type ImageUpdate struct {
	Service string `json:"service"`
	Title   string `json:"title"`
	Current string `json:"current"`
	Latest  string `json:"latest"`
	// State is "current", "available" (Latest is newer) or "custom" (an
	// image Honeycomb doesn't recognise as older, which it leaves alone).
	State   string `json:"state"`
	Enabled bool   `json:"enabled"`
}

// imageSlot reads and writes one service's image in the settings.
type imageSlot struct {
	service, title, latest string
	enabled                func(settings.Settings) bool
	get                    func(settings.Settings) string
	set                    func(*settings.Settings, string)
}

// PostgreSQL isn't here: a major version needs a dump and restore, not a
// new image.
var imageSlots = []imageSlot{
	{"synapse", "Synapse", settings.DefaultSynapseImage,
		func(settings.Settings) bool { return true },
		func(s settings.Settings) string { return s.Synapse.Image },
		func(s *settings.Settings, v string) { s.Synapse.Image = v }},
	{MASService, "Matrix Authentication Service", settings.DefaultMASImage,
		func(s settings.Settings) bool { return s.Auth.Enabled },
		func(s settings.Settings) string { return s.Auth.Image },
		func(s *settings.Settings, v string) { s.Auth.Image = v }},
	{"sygnal", "Sygnal (push)", settings.DefaultSygnalImage,
		func(s settings.Settings) bool { return s.Push.Enabled },
		func(s settings.Settings) string { return s.Push.Image },
		func(s *settings.Settings, v string) { s.Push.Image = v }},
	{"livekit", "LiveKit (calls)", settings.DefaultLiveKitImage,
		func(s settings.Settings) bool { return s.Calls.Enabled },
		func(s settings.Settings) string { return s.Calls.LiveKitImage },
		func(s *settings.Settings, v string) { s.Calls.LiveKitImage = v }},
	{"lk-jwt", "lk-jwt-service (calls)", settings.DefaultCallsAuthImage,
		func(s settings.Settings) bool { return s.Calls.Enabled },
		func(s settings.Settings) string { return s.Calls.AuthImage },
		func(s *settings.Settings, v string) { s.Calls.AuthImage = v }},
}

// Updates compares each service's image with the one this release pins.
func Updates(s settings.Settings) []ImageUpdate {
	var out []ImageUpdate
	for _, sl := range imageSlots {
		cur := sl.get(s)
		out = append(out, ImageUpdate{
			Service: sl.service, Title: sl.title, Current: cur, Latest: sl.latest,
			State: imageState(cur, sl.latest), Enabled: sl.enabled(s),
		})
	}
	for _, b := range s.Bridges {
		t, ok := bridges.Lookup(b.Type)
		if !ok {
			continue
		}
		u := ImageUpdate{
			Service: BridgeService(b.ID), Title: t.Title + " bridge (" + b.ID + ")",
			Current: bridgeImage(b, t), Latest: t.Image, Enabled: b.Enabled,
		}
		u.State = imageState(u.Current, u.Latest)
		out = append(out, u)
	}
	return out
}

func imageState(cur, latest string) string {
	switch {
	case cur == latest:
		return "current"
	case repo(cur) == repo(latest) && compareTags(tag(cur), tag(latest)) < 0:
		return "available"
	default:
		return "custom"
	}
}

func repo(ref string) string {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}

func tag(ref string) string {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[i+1:]
	}
	return "latest"
}

// compareTags compares version tags like v1.167.1 or 0.11.0 number by
// number. Tags that aren't versions compare as equal, so they're never
// offered as updates. So do different kinds of image, like meta's v26.12
// (Messenger) and ig-v26.12 (Instagram).
func compareTags(a, b string) int {
	a, igA := strings.CutPrefix(a, "ig-")
	b, igB := strings.CutPrefix(b, "ig-")
	if igA != igB {
		return 0
	}
	pa, okA := versionParts(a)
	pb, okB := versionParts(b)
	if !okA || !okB {
		return 0
	}
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func versionParts(t string) ([]int, bool) {
	t = strings.TrimPrefix(t, "v")
	// v0.0.1+abc1234 is a build of 0.0.1.
	if i := strings.IndexByte(t, '+'); i >= 0 {
		t = t[:i]
	}
	if t == "" {
		return nil, false
	}
	var out []int
	for _, p := range strings.Split(t, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// CompareVersions is compareTags for Honeycomb's own releases.
func CompareVersions(a, b string) int { return compareTags(a, b) }

// Update moves the given services to the images this release pins. It
// backs up the databases first (without uploads, to keep it quick), then
// applies each change the usual way, so a service that doesn't come up is
// rolled back to its old image.
func (m *Manager) Update(ctx context.Context, services []string, log func(string, ...any)) error {
	s := m.settings.Get()
	want := map[string]bool{}
	for _, svc := range services {
		want[svc] = true
	}
	var todo []ImageUpdate
	for _, u := range Updates(s) {
		if want[u.Service] && u.State == "available" {
			todo = append(todo, u)
			delete(want, u.Service)
		}
	}
	for svc := range want {
		return fmt.Errorf("there's no update for %s", svc)
	}
	if len(todo) == 0 {
		return fmt.Errorf("nothing to update")
	}

	log("Backing up first, so the update can be undone")
	b, err := m.Backup(ctx, "before updating", false, log)
	if err != nil {
		return fmt.Errorf("the backup before the update failed, so nothing was updated: %w", err)
	}

	for _, u := range todo {
		log("Updating %s: %s → %s", u.Title, tag(u.Current), tag(u.Latest))
		next := m.settings.Get()
		var err error
		switch {
		case u.Service == "synapse":
			next.Synapse.Image = u.Latest
			err = m.ApplySettings(ctx, next, log)
		case u.Service == MASService:
			next.Auth.Image = u.Latest
			err = m.ApplyAuth(ctx, next.Auth, "Update to "+tag(u.Latest), log)
		case u.Service == "sygnal":
			next.Push.Image = u.Latest
			err = m.ApplyPush(ctx, next.Push, log)
		case u.Service == "livekit":
			next.Calls.LiveKitImage = u.Latest
			err = m.ApplyCalls(ctx, next.Calls, log)
		case u.Service == "lk-jwt":
			next.Calls.AuthImage = u.Latest
			err = m.ApplyCalls(ctx, next.Calls, log)
		default:
			id, ok := bridgeID(u.Service)
			if !ok {
				err = fmt.Errorf("can't update %s", u.Service)
				break
			}
			err = m.updateBridgeImage(ctx, id, log)
		}
		if err != nil {
			return fmt.Errorf("updating %s failed: %w. The backup %s holds everything from before", u.Title, err, b.Name)
		}
	}
	log("Updated. The backup %s holds everything from before.", b.Name)
	return nil
}

// updateBridgeImage moves a bridge to the catalogue's image and restarts it;
// it goes back to the old image if the bridge doesn't come up.
func (m *Manager) updateBridgeImage(ctx context.Context, id string, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := cloneBridges(m.settings.Get())
	next := cloneBridges(prev)
	for i := range next.Bridges {
		if next.Bridges[i].ID == id {
			if t, ok := bridges.Lookup(next.Bridges[i].Type); ok {
				next.Bridges[i].Image = t.Image
			}
		}
	}
	b, t, err := bridgeOf(BridgeService(id), next)
	if err != nil {
		return err
	}
	if err := m.ensureImage(ctx, t.Image, log); err != nil {
		return err
	}
	if err := m.generateExample(ctx, t, t.Image, log); err != nil {
		return err
	}
	if _, err := m.settings.Update(func(cur *settings.Settings) error { cur.Bridges = next.Bridges; return nil }); err != nil {
		return err
	}
	if !b.Enabled {
		return nil
	}
	if err := m.refreshBridge(ctx, next, id, log); err != nil {
		failure := m.withLogs(ctx, BridgeService(id), err)
		log("The bridge didn't start; going back to its old image")
		m.settings.Update(func(cur *settings.Settings) error { cur.Bridges = prev.Bridges; return nil })
		if rerr := m.refreshBridge(ctx, prev, id, log); rerr != nil {
			return fmt.Errorf("%w; going back also failed: %v", failure, rerr)
		}
		return fmt.Errorf("rolled back: %w", failure)
	}
	return nil
}
