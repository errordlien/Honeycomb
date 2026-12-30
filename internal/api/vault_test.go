package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/vault"
)

func TestVaultRoutes(t *testing.T) {
	s := &Server{Vault: vault.New(t.TempDir(), 1<<30)}
	mux := http.NewServeMux()
	as := func(fn func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { fn(w, r, "@a:x") }
	}
	mux.Handle("GET /{app}", as(s.vaultList))
	mux.Handle("GET /{app}/{name}", as(s.vaultGet))
	mux.Handle("PUT /{app}/{name}", as(s.vaultPut))
	mux.Handle("DELETE /{app}/{name}", as(s.vaultDelete))
	do := func(method, path, body, match string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		switch match {
		case "":
		case "*":
			r.Header.Set("If-None-Match", "*")
		default:
			r.Header.Set("If-Match", match)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	check := func(w *httptest.ResponseRecorder, want int) {
		t.Helper()
		if w.Code != want {
			t.Fatalf("%d, want %d: %s", w.Code, want, w.Body)
		}
	}
	check(do("PUT", "/swarm/one", "hi", ""), 428)
	check(do("PUT", "/swarm/one", "hi", "*"), 200)
	check(do("PUT", "/swarm/one", "hi", "*"), 412)
	check(do("PUT", "/nope/one", "hi", "*"), 400)
	check(do("PUT", "/swarm/big", strings.Repeat("x", vault.MaxItem+1), "*"), 413)
	got := do("GET", "/swarm/one", "", "")
	check(got, 200)
	if got.Body.String() != "hi" {
		t.Fatal(got.Body)
	}
	check(do("DELETE", "/swarm/one", "", "*"), 428)
	check(do("DELETE", "/swarm/one", "", `"feed"`), 412)
	check(do("DELETE", "/swarm/one", "", got.Header().Get("ETag")), 200)
	check(do("GET", "/swarm/one", "", ""), 404)
	check(do("GET", "/swarm", "", ""), 200)
}

func TestVaultNeedsAToken(t *testing.T) {
	s := clientServer(t)
	w := httptest.NewRecorder()
	mux := http.NewServeMux()
	s.clientRoutes(mux)
	mux.ServeHTTP(w, httptest.NewRequest("GET", clientPrefix+"/store/swarm", nil))
	if w.Code != 401 {
		t.Fatal(w.Code, w.Body)
	}
}

func clientServer(t *testing.T) *Server {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(st *settings.Settings) error { st.SetupComplete = true; return nil }); err != nil {
		t.Fatal(err)
	}
	return &Server{Settings: store}
}
