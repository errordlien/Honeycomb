package checks

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func tlsServer(t *testing.T, cfg *tls.Config, roots *x509.CertPool) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = cfg
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots.AddCert(srv.Certificate())
	return srv.Listener.Addr().String()
}

func TestPQCheck(t *testing.T) {
	roots := x509.NewCertPool()
	modern := tlsServer(t, &tls.Config{}, roots)
	classical := tlsServer(t, &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}, roots)
	old := tlsServer(t, &tls.Config{MaxVersion: tls.VersionTLS12}, roots)
	const closed = "127.0.0.1:1"

	for _, tc := range []struct {
		name   string
		addrs  []string
		ok     bool
		detail string
		fix    string
	}{
		{"modern", []string{modern}, true, "yes (X25519MLKEM768)", ""},
		{"one classical", []string{modern, classical}, false, "no (X25519)", "Caddy to 2.10"},
		{"TLS 1.2", []string{old}, false, "needs TLS 1.3", "Caddy to 2.10"},
		{"unreachable", []string{modern, closed}, false, "couldn't connect", "connection problems"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := pqCheck(t.Context(), tc.addrs, "caddy", roots)
			if r.OK != tc.ok || r.Warn == tc.ok {
				t.Errorf("ok=%v warn=%v: %+v", r.OK, r.Warn, r)
			}
			if !strings.Contains(r.Detail, tc.detail) {
				t.Errorf("detail %q lacks %q", r.Detail, tc.detail)
			}
			if !strings.Contains(r.Fix, tc.fix) || (tc.ok && r.Fix != "") {
				t.Errorf("fix %q, want %q", r.Fix, tc.fix)
			}
		})
	}
}

func TestHTTPSAddrs(t *testing.T) {
	s := settings.Settings{ServerName: "example.com", PublicBaseURL: "https://matrix.example.com:8443/"}
	s.Auth.Enabled = true
	s.Auth.PublicURL = "https://example.com/"
	want := []string{"example.com:443", "matrix.example.com:8443"}
	if got := httpsAddrs(s); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
