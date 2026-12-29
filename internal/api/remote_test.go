package api

import (
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func TestGateway(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("172.18.0.3/16"), netip.MustParsePrefix("fd00:1::3/64")}
	for host, want := range map[string]bool{"172.18.0.1": true, "::ffff:172.18.0.1": true, "fd00:1::1": true, "172.18.0.5": false, "192.168.1.1": false, "": false} {
		if isGateway(host, own) != want {
			t.Errorf("%q: want %v", host, want)
		}
	}
}

func TestRemoteAddr(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Settings: store}
	for _, c := range []struct{ name, trusted, peer, forwarded, want string }{
		{"no proxy set", "", "172.18.0.5:1234", "9.9.9.9", "172.18.0.5"},
		{"the proxy", "172.18.0.5", "172.18.0.5:1234", "9.9.9.9", "9.9.9.9"},
		{"a made-up first hop", "172.18.0.5", "172.18.0.5:1234", "1.1.1.1, 9.9.9.9", "9.9.9.9"},
		{"two proxies", "172.18.0.0/16, 10.0.0.1", "172.18.0.5:1234", "9.9.9.9, 10.0.0.1", "9.9.9.9"},
		{"somebody else", "172.18.0.5", "192.168.1.9:1234", "9.9.9.9", "192.168.1.9"},
		{"no header", "172.18.0.5", "172.18.0.5:1234", "", "172.18.0.5"},
		{"junk", "172.18.0.5", "172.18.0.5:1234", "nonsense", "172.18.0.5"},
	} {
		store.Update(func(st *settings.Settings) error { st.Proxy.Trusted = c.trusted; return nil })
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		if got := s.remoteAddr(r); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	for _, bad := range []string{"0.0.0.0/0", "::/0", "caddy"} {
		if _, err := (settings.Proxy{Trusted: bad}).TrustedPrefixes(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
