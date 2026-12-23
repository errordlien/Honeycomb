package stack

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
)

const newBuild = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type fakeRegistry struct{ down bool }

func (r fakeRegistry) Tags(_ context.Context, repo, after string) ([]string, error) {
	if r.down {
		return nil, errors.New("no network")
	}
	if strings.HasSuffix(repo, "/discord") {
		return []string{"v0.7.6", "v0.7.10", "v0.7.7", "v0.2701.0", "v27.01"}, nil
	}
	if strings.HasSuffix(repo, "/honeycomb-wechat") {
		return []string{"v0.0.1"}, nil
	}
	if strings.HasSuffix(repo, "/googlechat") {
		return []string{"v0.5.1", "v0.5.2"}, nil
	}
	return []string{"v0.2701.0", "v26.12", "v27.01", "v26.11", "ig-v27.02", "ig-v26.12"}, nil
}

func (r fakeRegistry) Digest(context.Context, string, string) (string, error) {
	if r.down {
		return "", errors.New("no network")
	}
	return newBuild, nil
}

func versionManager(t *testing.T, bs ...settings.Bridge) *Manager {
	t.Helper()
	t.Setenv("HONEYCOMB_UPDATE_CHECK", "")
	st, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update(func(s *settings.Settings) error { s.Bridges, s.SetupComplete = bs, true; return nil }); err != nil {
		t.Fatal(err)
	}
	m := New(nil, st, Paths{})
	m.Registry = fakeRegistry{}
	return m
}

func TestBridgesFollowTheNewestVersion(t *testing.T) {
	const r = "dock.mau.dev/mautrix/"
	m := versionManager(t,
		settings.Bridge{ID: "whatsapp", Type: "whatsapp", Enabled: true, Image: r + "whatsapp:v26.12"},
		settings.Bridge{ID: "signal", Type: "signal", Enabled: true, Image: r + "signal:v26.12", Pinned: true},
		settings.Bridge{ID: "slack", Type: "slack", Image: r + "slack:v26.12"},
		settings.Bridge{ID: "instagram", Type: "instagram", Enabled: true, Image: r + "meta:ig-v26.12"},
		settings.Bridge{ID: "zulip", Type: "zulip", Enabled: true, Image: r + "zulip:v26.12", FailedImage: r + "zulip:v27.01"},
		settings.Bridge{ID: "discord", Type: "discord", Enabled: true, Image: r + "discord:v0.7.7"},
		settings.Bridge{ID: "irc", Type: "irc", Enabled: true, Image: r + "irc:latest"},
		settings.Bridge{ID: "gvoice", Type: "gvoice", Enabled: true, Image: "me/gvoice:v1"},
		settings.Bridge{ID: "meta", Type: "meta", Enabled: true, Image: r + "meta:v27.03"},
	)
	if err := m.CheckVersions(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, u := range m.Updates() {
		got[u.Service] = u.State + " " + u.LatestVersion
	}
	for svc, want := range map[string]string{
		"bridge-whatsapp": "available v27.01", "bridge-signal": "pinned v27.01", "bridge-instagram": "available v27.02",
		"bridge-discord": "available v0.7.10", "bridge-irc": "available build 01234567", "bridge-gvoice": "custom v27.01",
		"bridge-meta": "current v27.03",
	} {
		if got[svc] != want {
			t.Errorf("%s: %s, want %s", svc, got[svc], want)
		}
	}
	var auto []string
	for _, u := range m.AutoUpdates() {
		auto = append(auto, u.Service)
	}
	if want := []string{"bridge-whatsapp", "bridge-instagram", "bridge-discord", "bridge-irc"}; !slices.Equal(auto, want) {
		t.Errorf("updates by itself: %v, want %v", auto, want)
	}
	wa, _ := bridges.Lookup("whatsapp")
	if got := m.BridgeVersions(wa); !slices.Equal(got, []string{"v27.01", "v26.12", "v26.11"}) {
		t.Errorf("versions: %v", got)
	}

	// Losing the registry keeps what was known.
	m.Registry = fakeRegistry{down: true}
	if m.CheckVersions(context.Background()) == nil || m.VersionStatus().Error == "" {
		t.Error("no error without a network")
	}
	if m.BridgeVersions(wa)[0] != "v27.01" {
		t.Error("forgot the versions")
	}
}

func TestOfflineKeepsNewerBridges(t *testing.T) {
	const r = "dock.mau.dev/mautrix/"
	m := versionManager(t,
		settings.Bridge{ID: "whatsapp", Type: "whatsapp", Enabled: true, Image: r + "whatsapp:v99.01"},
		settings.Bridge{ID: "irc", Type: "irc", Enabled: true, Image: r + "irc@" + newBuild})
	for _, u := range m.Updates() {
		if strings.HasPrefix(u.Service, "bridge-") && (u.State != "current" || u.Latest != u.Current) {
			t.Errorf("%+v", u)
		}
	}
	if len(m.AutoUpdates()) != 0 {
		t.Error("would go back to an older version")
	}
}

func TestPickImage(t *testing.T) {
	m := versionManager(t)
	sig, _ := bridges.Lookup("signal")
	if img, err := m.pickImage(sig, "v26.10"); err != nil || img != "dock.mau.dev/mautrix/signal:v26.10" {
		t.Error(img, err)
	}
	if _, err := m.pickImage(sig, "latest"); err == nil {
		t.Error("latest is a commit, not a release")
	}
}

func TestAutoUpdateDue(t *testing.T) {
	t.Setenv("HONEYCOMB_UPDATE_CHECK", "")
	at := func(h int) time.Time { return time.Date(2026, 12, 24, h, 30, 0, 0, time.Local) }
	s := *settings.Defaults()
	s.SetupComplete = true
	s.Bridges = []settings.Bridge{{ID: "signal", Type: "signal", Enabled: true}}
	s.Backup.Schedule, s.Backup.Hour = "daily", 3
	if !AutoUpdateDue(s, at(4)) || AutoUpdateDue(s, at(3)) || AutoUpdateDue(s, at(12)) {
		t.Error("not at 4 am")
	}
	s.BridgesChecked = at(4).Format(time.RFC3339)
	if AutoUpdateDue(s, at(5)) || !AutoUpdateDue(s, at(4).AddDate(0, 0, 1)) {
		t.Error("not once a day")
	}
	s.BridgesChecked = ""
	s.Backup.LastError = "disk full"
	if AutoUpdateDue(s, at(4)) {
		t.Error("updates while backups fail")
	}
	s.Backup.LastError = ""
	s.Backup.Hour = 23
	if !AutoUpdateDue(s, at(0)) {
		t.Error("not after midnight")
	}
	t.Setenv("HONEYCOMB_UPDATE_CHECK", "off")
	if AutoUpdateDue(s, at(0)) {
		t.Error("updates though it's turned off")
	}
}
