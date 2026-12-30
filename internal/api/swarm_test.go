package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func TestSwarmPageOnlyOnTheMatrixAddress(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	turn := func(on bool) {
		store.Update(func(s *settings.Settings) error {
			s.PublicBaseURL, s.SetupComplete, s.Swarm.Enabled = "https://matrix.example.com/", true, on
			return nil
		})
	}
	var seen *http.Request
	swarm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		io.WriteString(w, "swarm")
	}))
	defer swarm.Close()
	s := &Server{Settings: store}
	h := s.swarmTo(swarm.URL, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "honeycomb") }))
	ask := func(host, path string) (int, string) {
		seen = nil
		r := httptest.NewRequest("GET", path, nil)
		r.Host = host
		r.Header.Set("Cookie", "honeycomb_session=secret; swarm=theirs; other=1")
		r.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}

	turn(true)
	for _, host := range []string{"matrix.example.com", "MATRIX.example.com:443"} {
		if code, body := ask(host, "/_honeycomb/swarm/api/state?since=1"); code != 200 || body != "swarm" {
			t.Fatalf("%s: %d %s", host, code, body)
		}
		if seen.Header.Get("Cookie") != "swarm=theirs" || seen.Header.Get("Authorization") != "" || seen.URL.String() != "/_honeycomb/swarm/api/state?since=1" {
			t.Errorf("Swarm was sent %s %v", seen.URL, seen.Header)
		}
	}
	for _, host := range []string{"192.168.1.10:8080", "honeycomb.example.com", "matrix.example.com.evil.test"} {
		if code, _ := ask(host, "/_honeycomb/swarm/"); code != 404 || seen != nil {
			t.Errorf("%s: %d", host, code)
		}
	}
	if _, body := ask("matrix.example.com", "/_honeycomb/swarming"); body != "honeycomb" {
		t.Error("took a path that isn't Swarm's")
	}
	// Only what's under /_honeycomb/swarm/ goes through, however it's written.
	for _, path := range []string{"/_honeycomb/swarm/../../internal/ticket", "/_honeycomb/swarm/%2e%2e/%2e%2e/internal/ticket"} {
		if ask("matrix.example.com", path); seen != nil {
			t.Errorf("%s reached %s", path, seen.URL)
		}
	}
	turn(false)
	if code, _ := ask("matrix.example.com", "/_honeycomb/swarm/"); code != 404 || seen != nil {
		t.Error("answers while it's off")
	}
}
