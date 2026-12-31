package proxy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"gopkg.in/yaml.v3"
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

func TestMASRoutes(t *testing.T) {
	s := settings.Settings{ServerName: "tuparker.com", PublicBaseURL: "https://matrix.tuparker.com/", Proxy: settings.Proxy{Upstream: "192.168.1.10:8008"}}
	s.Auth.PublicURL, s.Auth.HostPort = "https://auth.tuparker.com/", 8090
	for _, kind := range []string{"caddy", "nginx", "traefik"} {
		c, err := Generate(kind, s)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"auth.tuparker.com", "192.168.1.10:8090", "(login|logout|refresh)"} {
			if !strings.Contains(c.Text, want) {
				t.Errorf("%s config lacks %q:\n%s", kind, want, c.Text)
			}
		}
	}
	nginx, _ := Generate("nginx", s)
	if strings.Index(nginx.Text, "(login|logout|refresh)") > strings.Index(nginx.Text, "location ~ ^(/_matrix") {
		t.Error("nginx: the MAS location must come before the general Matrix one")
	}
	s.Auth.PublicURL = ""
	c, _ := Generate("caddy", s)
	if strings.Contains(c.Text, "8090") {
		t.Error("MAS routes shown before MAS is set up")
	}
}

func TestPushRoute(t *testing.T) {
	s := settings.Settings{ServerName: "tuparker.com", PublicBaseURL: "https://matrix.tuparker.com/", Proxy: settings.Proxy{Upstream: "192.168.1.10:8008"}}
	s.Push.Enabled, s.Push.HostPort = true, 5005
	for _, kind := range []string{"caddy", "nginx", "traefik"} {
		c, _ := Generate(kind, s)
		if !strings.Contains(c.Text, "/_matrix/push/") || !strings.Contains(c.Text, "192.168.1.10:5005") {
			t.Errorf("%s has no push route:\n%s", kind, c.Text)
		}
	}
	nginx, _ := Generate("nginx", s)
	if strings.Index(nginx.Text, "/_matrix/push/") > strings.Index(nginx.Text, "location ~ ^(/_matrix") {
		t.Error("nginx: push location must come before the general Matrix one")
	}
}

func TestCallsRoutes(t *testing.T) {
	s := settings.Settings{ServerName: "tuparker.com", PublicBaseURL: "https://matrix.tuparker.com/", Proxy: settings.Proxy{Upstream: "192.168.1.10:8008"}}
	if strings.Contains(WellKnownClient(s), "rtc_foci") {
		t.Error("rtc_foci without calls")
	}
	s.Calls = settings.DefaultCalls()
	s.Calls.Enabled, s.Calls.PublicURL = true, "https://rtc.tuparker.com/"
	s.Calls.Secrets = settings.NewCallsSecrets()
	if want := `"org.matrix.msc4143.rtc_foci":[{"livekit_service_url":"https://rtc.tuparker.com/livekit/jwt","type":"livekit"}]`; !strings.Contains(WellKnownClient(s), want) {
		t.Errorf("well-known = %s", WellKnownClient(s))
	}
	for _, kind := range []string{"caddy", "nginx", "traefik"} {
		c, _ := Generate(kind, s)
		for _, want := range []string{"rtc.tuparker.com", "192.168.1.10:7880", "192.168.1.10:8092"} {
			if !strings.Contains(c.Text, want) {
				t.Errorf("%s: no %s:\n%s", kind, want, c.Text)
			}
		}
	}
	nginx, _ := Generate("nginx", s)
	if !strings.Contains(nginx.Text, "proxy_pass http://192.168.1.10:8092/;") || !strings.Contains(nginx.Text, `proxy_set_header Connection "upgrade"`) {
		t.Error("nginx: token service must strip the prefix and LiveKit needs WebSocket upgrades")
	}
}

func TestAIRoutes(t *testing.T) {
	s := cfg()
	s.AI = settings.AI{PublicURL: "https://ai.example.com/"}
	for _, kind := range []string{"caddy", "nginx", "traefik"} {
		if c, _ := Generate(kind, s); strings.Contains(c.Text, "ai.example.com") {
			t.Errorf("%s: AI host routed while AI access is off", kind)
		}
	}
	s.AI.Enabled = true
	// Only AI paths may reach Honeycomb.
	own := `^(/(mcp|oauth|[.]well-known)(/|$)|/[.]well-known/oauth-(protected-resource|authorization-server)(/|$))`
	shared := `^(/ai/(mcp|oauth|[.]well-known)(/|$)|/[.]well-known/oauth-(protected-resource|authorization-server)/ai(/|$))`
	check := func(want map[string][]string) {
		t.Helper()
		for kind, lines := range want {
			c, err := Generate(kind, s)
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range lines {
				if !strings.Contains(c.Text, l) {
					t.Errorf("%s: missing %q in\n%s", kind, l, c.Text)
				}
			}
			if kind == "traefik" {
				if err := yaml.Unmarshal([]byte(c.Text), &map[string]any{}); err != nil {
					t.Error(err)
				}
			}
		}
	}
	check(map[string][]string{
		"caddy":   {"ai.example.com {", "@ai path_regexp " + own + "\n", "respond 404"},
		"nginx":   {"server_name ai.example.com;", "location ~ " + own + " {", "return 404;", "proxy_set_header Host ai.example.com;"},
		"traefik": {"Host(`ai.example.com`) && PathRegexp(`" + own + "`)"},
	})
	// On the Matrix address they go in the Matrix block.
	host := s.PublicHost()
	s.AI.PublicURL = "https://" + host + "/ai/"
	check(map[string][]string{
		"caddy":   {host + " {\n\t# AI access (MCP)\n\t@ai path_regexp " + shared + "\n"},
		"nginx":   {"location ~ " + shared + " {", "proxy_set_header Host " + host + ";"},
		"traefik": {"Host(`" + host + "`) && PathRegexp(`" + shared + "`)"},
	})
	for _, kind := range []string{"caddy", "nginx"} {
		c, _ := Generate(kind, s)
		if strings.Contains(c.Text, "404") || strings.Count(c.Text, "server_name "+host)+strings.Count(c.Text, "\n"+host+" {") != 1 {
			t.Errorf("%s: the Matrix address needs one block\n%s", kind, c.Text)
		}
	}
}

func TestClientAPIRoutes(t *testing.T) {
	var cl map[string]map[string]string
	json.Unmarshal([]byte(WellKnownClient(cfg())), &cl)
	if cl["net.hive.honeycomb"]["api"] != "https://matrix.tuparker.com/_honeycomb/client/v1" {
		t.Errorf("well-known api = %v", cl["net.hive.honeycomb"])
	}
	for kind, want := range map[string]string{
		"caddy":   "reverse_proxy /_honeycomb/* 192.168.1.10:8080",
		"nginx":   "location /_honeycomb/ {\n        proxy_pass http://192.168.1.10:8080;",
		"traefik": "PathPrefix(`/_honeycomb/`)",
	} {
		c, err := Generate(kind, cfg())
		if err != nil || !strings.Contains(c.Text, want) {
			t.Errorf("%s: missing %q\n%s", kind, want, c.Text)
		}
	}
}

// everything has every service on, with the default host ports.
func everything(upstream string) settings.Settings {
	s := cfg()
	s.Proxy.Upstream = upstream
	s.Auth.PublicURL = "https://auth.tuparker.com/"
	s.Push.Enabled = true
	s.Calls.Enabled, s.Calls.PublicURL = true, "https://rtc.tuparker.com/"
	s.Calls.Secrets = settings.NewCallsSecrets()
	s.AI = settings.AI{Enabled: true, PublicURL: "https://matrix.tuparker.com/ai/"}
	return s
}

var containers = []string{"honeycomb-synapse:8008", "honeycomb:8080", "honeycomb-mas:8080", "honeycomb-sygnal:5000", "honeycomb-livekit:7880", "honeycomb-lk-jwt:8080"}

func TestContainersByDefault(t *testing.T) {
	// Naming Synapse's own container is the same as leaving it empty.
	for _, up := range []string{"", "honeycomb-synapse:8008"} {
		for _, kind := range []string{"caddy", "nginx", "traefik"} {
			c, err := Generate(kind, everything(up))
			if err != nil || !c.ByName {
				t.Fatalf("%s: byName = %v, %v", kind, c.ByName, err)
			}
			for _, want := range containers {
				if !strings.Contains(c.Text, want) {
					t.Errorf("%s: no %s in\n%s", kind, want, c.Text)
				}
			}
			for _, port := range []string{"YOUR-SERVER-IP", ":8090", ":5005", ":8092"} {
				if strings.Contains(c.Text, port) {
					t.Errorf("%s: %s in a config for containers", kind, port)
				}
			}
			// nginx only follows a replaced container through a variable.
			if kind == "nginx" && strings.Contains(c.Text, "proxy_pass http://honeycomb") {
				t.Errorf("nginx looks the name up only once:\n%s", c.Text)
			}
		}
	}
}

func TestServerAddress(t *testing.T) {
	// The port Synapse publishes wins over one left behind in the address.
	for _, up := range []string{"192.168.1.10", "192.168.1.10:8008", "http://192.168.1.10:8008/"} {
		s := everything(up)
		s.Synapse.HostPort = 8118
		for _, kind := range []string{"caddy", "nginx", "traefik"} {
			c, _ := Generate(kind, s)
			for _, port := range []string{"8118", "8080", "8090", "5005", "7880", "8092"} {
				if !strings.Contains(c.Text, "192.168.1.10:"+port) {
					t.Errorf("%s with %q: port %s missing", kind, up, port)
				}
			}
			if c.ByName || strings.Contains(c.Text, "192.168.1.10:8008") {
				t.Errorf("%s with %q:\n%s", kind, up, c.Text)
			}
		}
	}
	s := everything("192.168.1.10:9000")
	s.Synapse.HostPort = 0
	if got := Upstream(s); got != "192.168.1.10:9000" {
		t.Errorf("own port = %s", got)
	}
	// A service without a port can only be reached by name.
	s = everything("192.168.1.10")
	s.Push.HostPort = 0
	if c, _ := Generate("caddy", s); !c.ByName || !strings.Contains(c.Text, "honeycomb-sygnal:5000") {
		t.Errorf("unpublished Sygnal:\n%s", c.Text)
	}
	s = everything("fd00::10")
	if got := Upstream(s); got != "[fd00::10]:8008" {
		t.Errorf("IPv6 = %s", got)
	}
}

func TestCallsThroughCaddy(t *testing.T) {
	s := everything("")
	// Until it's chosen there's only a note: stock Caddy refuses the block.
	c, _ := Generate("caddy", s)
	for _, l := range strings.Split(c.Text, "\n") {
		if strings.Contains(l, "layer4") && !strings.HasPrefix(l, "#") {
			t.Errorf("layer4 block without the option:\n%s", c.Text)
		}
	}
	if !strings.Contains(c.Text, "caddy-l4") || !strings.Contains(c.Text, "publish 7881/TCP") {
		t.Errorf("no note about caddy-l4:\n%s", c.Text)
	}
	s.Calls.MediaProxy = true
	c, _ = Generate("caddy", s)
	for _, want := range []string{"tcp/:7881 {", "proxy tcp/honeycomb-livekit:7881", "udp/:7882 {", "proxy udp/honeycomb-livekit:7882", "publish 7881/TCP"} {
		if !strings.Contains(c.Text, want) {
			t.Errorf("missing %q in\n%s", want, c.Text)
		}
	}
	// Global options only work as the first block.
	for _, l := range strings.Split(c.Text, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			if l != "{" {
				t.Errorf("the first block is %q", l)
			}
			break
		}
	}
	s.Proxy.Upstream = "192.168.1.10"
	if c, _ = Generate("caddy", s); !strings.Contains(c.Text, "proxy udp/192.168.1.10:7882") {
		t.Errorf("by address:\n%s", c.Text)
	}
	s.Proxy.Kind = "nginx"
	if s.Validate() == nil {
		t.Error("nginx accepted for calls through Caddy")
	}
}
