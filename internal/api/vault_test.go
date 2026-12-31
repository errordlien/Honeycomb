package api

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestVaultUploadThatStops(t *testing.T) {
	usual := idle
	idle = 200 * time.Millisecond
	defer func() { idle = usual }()
	s := &Server{Vault: vault.New(t.TempDir(), 1<<30)}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /{app}/{name}", func(w http.ResponseWriter, r *http.Request) { s.vaultPut(w, r, "@a:x") })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(conn, "PUT /swarm/one HTTP/1.1\r\nHost: x\r\nIf-None-Match: *\r\nContent-Length: 10\r\n\r\n")
	// Slow is fine, as long as something comes.
	for range 4 {
		time.Sleep(100 * time.Millisecond)
		io.WriteString(conn, "x")
	}
	start := time.Now()
	answer, _ := io.ReadAll(conn)
	if !strings.HasPrefix(string(answer), "HTTP/1.1 408") || time.Since(start) > 5*time.Second {
		t.Errorf("after %v: %s", time.Since(start), answer)
	}
}
