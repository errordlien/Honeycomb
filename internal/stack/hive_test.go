package stack

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/errordlien/honeycomb/internal/hive"
	"github.com/errordlien/honeycomb/internal/settings"
)

func TestHiveSettings(t *testing.T) {
	const user = "@erin:honeycomb.test"
	stored, puts := "", 0
	// What another app stores right after our first write.
	overwrite := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrix/client/v3/user/"+user+"/account_data/net.hive.settings.shared" ||
			r.URL.Query().Get("user_id") != user || r.Header.Get("Authorization") != "Bearer as-token" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		switch {
		case r.Method == http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			stored = string(body)
			if puts++; puts == 1 && overwrite != "" {
				stored = overwrite
			}
			io.WriteString(w, "{}")
		case stored == "":
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"errcode":"M_NOT_FOUND"}`)
		default:
			io.WriteString(w, stored)
		}
	}))
	defer srv.Close()
	old := synapseURL
	synapseURL = srv.URL
	defer func() { synapseURL = old }()

	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{settings: store}
	if _, err := m.HiveSettings(t.Context(), user, hive.Shared); !errors.Is(err, ErrNoHiveSettings) {
		t.Errorf("before setup: %v", err)
	}
	if _, err := store.Update(func(s *settings.Settings) error {
		s.SetupComplete = true
		s.AI.PublicURL = "https://matrix.honeycomb.test/ai/"
		s.DoublePuppet.ASToken = "as-token"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	doc, err := m.HiveSettings(t.Context(), user, hive.Shared)
	if err != nil || doc.Get("theme", new(string)) {
		t.Fatalf("nothing stored yet: %v", err)
	}
	overwrite = `{"version":1,"entries":{"language":{"value":"en-AU","at":5,"by":"aaaaaaaa"}}}`
	if err := m.SetHiveSetting(t.Context(), user, hive.Shared, "theme", "light"); err != nil {
		t.Fatal(err)
	}
	if doc, err = m.HiveSettings(t.Context(), user, hive.Shared); err != nil {
		t.Fatal(err)
	}
	var theme, language string
	if !doc.Get("theme", &theme) || theme != "light" || !doc.Get("language", &language) || language != "en-AU" {
		t.Errorf("a change got lost: %s", stored)
	}

	stored, puts = `{"version":2,"entries":{}}`, 0
	if err := m.SetHiveSetting(t.Context(), user, hive.Shared, "theme", "dark"); !errors.Is(err, hive.ErrNewer) || puts != 0 {
		t.Errorf("wrote over a newer format: %v", err)
	}
}
