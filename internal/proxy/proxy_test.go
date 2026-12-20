package proxy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func cfg() settings.Settings {
	s := *settings.Defaults()
	s.ServerName = "tuparker.com"
	s.PublicBaseURL = "https://matrix.tuparker.com/"
	s.Proxy.Upstream = "192.168.1.10:8008"
	return s
}

func TestWellKnown(t *testing.T) {
	var srv map[string]string
	if err := json.Unmarshal([]byte(WellKnownServer(cfg())), &srv); err != nil || srv["m.server"] != "matrix.tuparker.com:443" {
		t.Fatalf("server well-known = %v %v", srv, err)
	}
	var cl map[string]map[string]string
	if err := json.Unmarshal([]byte(WellKnownClient(cfg())), &cl); err != nil || cl["m.homeserver"]["base_url"] != "https://matrix.tuparker.com" {
		t.Fatalf("client well-known = %v %v", cl, err)
	}
}

func TestGenerators(t *testing.T) {
	for _, kind := range []string{"caddy", "nginx", "traefik"} {
		c, err := Generate(kind, cfg())
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"matrix.tuparker.com", "192.168.1.10:8008"} {
			if !strings.Contains(c.Text, want) {
				t.Errorf("%s config is missing %q", kind, want)
			}
		}
		if kind != "traefik" && !strings.Contains(c.Text, "tuparker.com {") && !strings.Contains(c.Text, "server_name tuparker.com;") {
			t.Errorf("%s config has no block for the delegating domain", kind)
		}
	}
	if c, _ := Generate("traefik", cfg()); !strings.Contains(c.Text, "192.168.1.10:8080") {
		t.Error("traefik should route .well-known to Honeycomb")
	}
	if _, err := Generate("apache", cfg()); err == nil {
		t.Error("expected an error for an unknown proxy")
	}
}

func TestNginxKeepsRawPath(t *testing.T) {
	c, _ := Generate("nginx", cfg())
	if !strings.Contains(c.Text, "proxy_pass http://192.168.1.10:8008;") {
		t.Error("proxy_pass must not have a URI part, or nginx rewrites Matrix paths")
	}
}
