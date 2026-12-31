package stack

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func swarmOn(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *settings.Settings) error {
		s.ServerName, s.PublicBaseURL, s.SetupComplete = "example.com", "https://matrix.example.com/", true
		s.Swarm.Enabled, s.Swarm.Secrets = true, settings.NewSwarmSecrets()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return New(inspectOnly{}, store, Paths{Local: dir, Host: "/host"})
}

func TestSwarmCalls(t *testing.T) {
	m := swarmOn(t)
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+m.settings.Get().Swarm.Secrets.Admin {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var body struct{ User string }
		json.NewDecoder(r.Body).Decode(&body)
		got = append(got, r.URL.Path+" "+body.User)
		w.Write([]byte(`{"url":"https://matrix.example.com/_honeycomb/swarm/#t=x"}`))
	}))
	defer srv.Close()
	old := swarmURL
	swarmURL = srv.URL
	defer func() { swarmURL = old }()

	link, err := m.SwarmTicket(t.Context(), "@a:example.com")
	if err != nil || link != "https://matrix.example.com/_honeycomb/swarm/#t=x" {
		t.Fatal(link, err)
	}
	if err := errors.Join(m.SwarmSignOut(t.Context(), "@a:example.com"), m.SwarmEnd(t.Context(), "@a:example.com")); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[1] != "/internal/signout @a:example.com" || got[2] != "/internal/end @a:example.com" {
		t.Error(got)
	}

	m.settings.Update(func(s *settings.Settings) error { s.Swarm.Enabled = false; return nil })
	if _, err := m.SwarmTicket(t.Context(), "@a:example.com"); !errors.Is(err, ErrSwarmOff) {
		t.Error(err)
	}
	if err := m.SwarmSignOut(t.Context(), "@a:example.com"); err != nil {
		t.Error("signing out fails while Swarm is off:", err)
	}
	if len(got) != 3 {
		t.Error("asked while it's off")
	}
}

func TestSwarmAccountIsReserved(t *testing.T) {
	m := swarmOn(t)
	for _, on := range []bool{true, false} {
		s, _ := m.settings.Update(func(s *settings.Settings) error { s.Swarm.Enabled = on; return nil })
		if hidden := m.hiddenUser(s); !hidden("@swarm:example.com") || hidden("@errol:example.com") {
			t.Errorf("on = %v: the wrong accounts are hidden", on)
		}
	}
	if err := m.ApplySwarm(t.Context(), settings.Swarm{Bot: "other"}, func(string, ...any) {}); err == nil {
		t.Error("the name changed after it was used")
	}
}

func TestCopySwarm(t *testing.T) {
	m := swarmOn(t)
	if found, err := m.copySwarm(); found || err != nil {
		t.Fatal(found, err)
	}
	for name, text := range map[string]string{"people/a/who": "@a:example.com", "people/a/chat.tmp": "half", "lock": "", "identity": "x", "sessions.json": "{}"} {
		path := filepath.Join(m.paths.local("swarm"), name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if found, err := m.copySwarm(); !found || err != nil {
		t.Fatal(found, err)
	}
	os.WriteFile(filepath.Join(m.paths.local("swarm"), "people/a/who"), []byte("changed"), 0o600)
	if who, _ := os.ReadFile(filepath.Join(m.swarmCopy(), "people/a/who")); string(who) != "@a:example.com" {
		t.Errorf("the copy has %q", who)
	}
	for _, gone := range []string{"lock", "people/a/chat.tmp"} {
		if _, err := os.Stat(filepath.Join(m.swarmCopy(), gone)); err == nil {
			t.Error(gone, "was copied")
		}
	}
}
