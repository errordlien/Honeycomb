// Package proxy generates reverse proxy config for Caddy, nginx and Traefik.
// Honeycomb never runs or edits the user's proxy; it hands them a block to
// paste and checks the result from outside.
package proxy

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/errordlien/honeycomb/internal/ai"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
)

// Config is the generated text for one proxy.
type Config struct {
	Kind     string `json:"kind"`
	Filename string `json:"filename"`
	Text     string `json:"text"`
	Notes    string `json:"notes"`
}

// WellKnownServer is the body of /.well-known/matrix/server.
func WellKnownServer(s settings.Settings) string {
	b, _ := json.Marshal(map[string]string{"m.server": s.PublicHost() + ":443"})
	return string(b)
}

// WellKnownClient is the body of /.well-known/matrix/client.
func WellKnownClient(s settings.Settings) string {
	base := strings.TrimSuffix(s.PublicBaseURL, "/")
	body := map[string]any{
		"m.homeserver": map[string]string{"base_url": base},
		// Apps (Nectar) find Honeycomb's client API here.
		"net.hive.honeycomb": map[string]string{"api": base + ClientPath + "client/v1"},
	}
	if CallsEnabled(s) {
		// Older MatrixRTC clients find the call token service here; newer
		// ones ask Synapse's /rtc/transports, which Honeycomb also sets.
		body["org.matrix.msc4143.rtc_foci"] = render.RTCFoci(s)
	}
	b, _ := json.Marshal(body)
	return string(b)
}

// CallsEnabled reports whether the proxy should route the calls host.
func CallsEnabled(s settings.Settings) bool {
	return s.Calls.Enabled && s.Calls.HasSecrets() && s.Calls.Host() != ""
}

// LiveKitUpstream is where the proxy reaches LiveKit's signalling.
func LiveKitUpstream(s settings.Settings) string {
	if s.Calls.HostPort == 0 {
		return "honeycomb-livekit:7880"
	}
	return fmt.Sprintf("%s:%d", upstreamHost(s), s.Calls.HostPort)
}

// CallsAuthUpstream is where the proxy reaches lk-jwt-service.
func CallsAuthUpstream(s settings.Settings) string {
	if s.Calls.AuthHostPort == 0 {
		return "honeycomb-lk-jwt:8080"
	}
	return fmt.Sprintf("%s:%d", upstreamHost(s), s.Calls.AuthHostPort)
}

func upstreamHost(s settings.Settings) string {
	host := "YOUR-SERVER-IP"
	if s.Proxy.Upstream != "" {
		if h, _, ok := strings.Cut(s.Proxy.Upstream, ":"); ok {
			host = h
		}
	}
	return host
}

// Upstream is where the proxy should send Matrix traffic.
func Upstream(s settings.Settings) string {
	if s.Proxy.Upstream != "" {
		return s.Proxy.Upstream
	}
	if s.Synapse.HostPort > 0 {
		return fmt.Sprintf("YOUR-SERVER-IP:%d", s.Synapse.HostPort)
	}
	return "honeycomb-synapse:8008"
}

// HoneycombUpstream is where the proxy reaches Honeycomb's own web server,
// which serves the .well-known files for proxies that can't.
func HoneycombUpstream(s settings.Settings) string {
	host := "YOUR-SERVER-IP"
	if s.Proxy.Upstream != "" {
		if h, _, ok := strings.Cut(s.Proxy.Upstream, ":"); ok {
			host = h
		}
	}
	return host + ":8080"
}

// ClientPath is the part of the Matrix address the proxy sends to
// Honeycomb itself: its client API for apps, never the admin pages.
const ClientPath = "/_honeycomb/"

// MASCompatPattern matches the old-style login routes MAS takes over from
// Synapse once sign-in moves to MAS.
const MASCompatPattern = `^/_matrix/client/[^/]+/(login|logout|refresh)`

// MASHost is the host part of the sign-in address, or "" when MAS isn't set up.
func MASHost(s settings.Settings) string {
	if s.Auth.PublicURL == "" {
		return ""
	}
	u, err := url.Parse(s.Auth.PublicURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// MASUpstream is where the proxy reaches MAS.
func MASUpstream(s settings.Settings) string {
	if s.Auth.HostPort == 0 {
		return "honeycomb-mas:8080"
	}
	host := "YOUR-SERVER-IP"
	if s.Proxy.Upstream != "" {
		if h, _, ok := strings.Cut(s.Proxy.Upstream, ":"); ok {
			host = h
		}
	}
	return fmt.Sprintf("%s:%d", host, s.Auth.HostPort)
}

// PushEnabled reports whether the proxy should route push to Sygnal.
func PushEnabled(s settings.Settings) bool { return s.Push.Enabled }

// SygnalUpstream is where the proxy reaches Sygnal.
func SygnalUpstream(s settings.Settings) string {
	if s.Push.HostPort == 0 {
		return "honeycomb-sygnal:5000"
	}
	host := "YOUR-SERVER-IP"
	if s.Proxy.Upstream != "" {
		if h, _, ok := strings.Cut(s.Proxy.Upstream, ":"); ok {
			host = h
		}
	}
	return fmt.Sprintf("%s:%d", host, s.Push.HostPort)
}

// AIEnabled reports whether the proxy should route AI access.
func AIEnabled(s settings.Settings) bool { return s.AI.Enabled && s.AI.Host() != "" }

// Generate returns config for kind (caddy, nginx or traefik).
func Generate(kind string, s settings.Settings) (Config, error) {
	switch kind {
	case "caddy":
		return caddy(s), nil
	case "nginx":
		return nginx(s), nil
	case "traefik":
		return traefik(s), nil
	}
	return Config{}, fmt.Errorf("unknown proxy %q", kind)
}

func serverHost(s settings.Settings) string {
	return strings.Split(s.ServerName, ":")[0]
}

func caddy(s settings.Settings) Config {
	up := Upstream(s)
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by Honeycomb for %s\n", s.ServerName)
	if s.Delegated() {
		fmt.Fprintf(&b, `
# Add these lines to your existing %[1]s site block if you already have one.
%[1]s {
	header /.well-known/matrix/* Content-Type application/json
	header /.well-known/matrix/* Access-Control-Allow-Origin *
	respond /.well-known/matrix/server `+"`%[2]s`"+`
	respond /.well-known/matrix/client `+"`%[3]s`"+`
}
`, serverHost(s), WellKnownServer(s), WellKnownClient(s))
	}
	mas := MASHost(s)
	if mas != "" {
		fmt.Fprintf(&b, `
# Sign-in (Matrix Authentication Service)
%[1]s {
	reverse_proxy %[2]s
}
`, mas, MASUpstream(s))
	}
	if CallsEnabled(s) {
		fmt.Fprintf(&b, `
# Calls (LiveKit and its token service). Audio and video don't go through
# Caddy: forward %[4]d/TCP and %[5]d/UDP on your router to this server.
%[1]s {
	handle_path /livekit/jwt/* {
		reverse_proxy %[2]s
	}
	handle {
		reverse_proxy %[3]s
	}
}
`, s.Calls.Host(), CallsAuthUpstream(s), LiveKitUpstream(s), s.Calls.TCPPort, s.Calls.UDPPort)
	}
	if AIEnabled(s) && !s.AIShared() {
		// Only the paths AI access uses, so an old block left behind after
		// the address changes can't show Honeycomb's own pages.
		fmt.Fprintf(&b, `
# AI access (MCP). Only these paths go to Honeycomb.
%[1]s {
	@ai path_regexp %[2]s
	handle @ai {
		reverse_proxy %[3]s
	}
	handle {
		respond 404
	}
}
`, s.AI.Host(), ai.PathPattern(s.AI), HoneycombUpstream(s))
	}
	fmt.Fprintf(&b, `
%[1]s {
`, s.PublicHost())
	if mas != "" {
		fmt.Fprintf(&b, `	@mas path_regexp %[1]s
	handle @mas {
		reverse_proxy %[2]s
	}
`, MASCompatPattern, MASUpstream(s))
	}
	if AIEnabled(s) && s.AIShared() {
		fmt.Fprintf(&b, `	# AI access (MCP)
	@ai path_regexp %[1]s
	handle @ai {
		reverse_proxy %[2]s
	}
`, ai.PathPattern(s.AI), HoneycombUpstream(s))
	}
	if PushEnabled(s) {
		fmt.Fprintf(&b, "\treverse_proxy /_matrix/push/* %s\n", SygnalUpstream(s))
	}
	fmt.Fprintf(&b, `	reverse_proxy /_matrix/* %[2]s
	reverse_proxy /_synapse/client/* %[2]s
	# Honeycomb's API for apps (bridge logins from Nectar)
	reverse_proxy %[3]s* %[4]s
`, s.PublicHost(), up, ClientPath, HoneycombUpstream(s))
	if !s.Delegated() {
		fmt.Fprintf(&b, `	header /.well-known/matrix/* Content-Type application/json
	header /.well-known/matrix/* Access-Control-Allow-Origin *
	respond /.well-known/matrix/server `+"`%s`"+`
	respond /.well-known/matrix/client `+"`%s`"+`
`, WellKnownServer(s), WellKnownClient(s))
	}
	b.WriteString("}\n")
	return Config{
		Kind:     "caddy",
		Filename: "Caddyfile",
		Text:     b.String(),
		Notes:    "Caddy gets TLS certificates by itself. Federation runs over port 443 through the .well-known delegation, so port 8448 isn't needed. Caddy 2.10 and newer use post-quantum key exchange by default. Reload Caddy after pasting.",
	}
}

func nginx(s settings.Settings) Config {
	up := Upstream(s)
	maxBody := fmt.Sprintf("%dM", s.Synapse.MaxUploadMB)
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by Honeycomb for %s\n", s.ServerName)
	fmt.Fprintf(&b, "# Replace the certificate paths with your own (for example from certbot).\n")
	wellKnown := fmt.Sprintf(`
    location = /.well-known/matrix/server {
        default_type application/json;
        add_header Access-Control-Allow-Origin *;
        return 200 '%s';
    }
    location = /.well-known/matrix/client {
        default_type application/json;
        add_header Access-Control-Allow-Origin *;
        return 200 '%s';
    }
`, WellKnownServer(s), WellKnownClient(s))
	if s.Delegated() {
		fmt.Fprintf(&b, `
# Add the two location blocks to your existing %[1]s server block if you have one.
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name %[1]s;
    ssl_certificate     /etc/ssl/%[1]s/fullchain.pem;
    ssl_certificate_key /etc/ssl/%[1]s/privkey.pem;
%[2]s}
`, serverHost(s), wellKnown)
	}
	extra := ""
	if !s.Delegated() {
		extra = wellKnown
	}
	pushLocation := ""
	if PushEnabled(s) {
		pushLocation = fmt.Sprintf(`
    # Push notifications for Nectar go to Sygnal.
    location ^~ /_matrix/push/ {
        proxy_pass http://%s;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header Host $host;
    }
`, SygnalUpstream(s))
	}
	mas := MASHost(s)
	masLocation := ""
	if mas != "" {
		masLocation = fmt.Sprintf(`
    # Logins go to MAS. This must come before the /_matrix location.
    location ~ %s {
        proxy_pass http://%s;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
    }
`, MASCompatPattern, MASUpstream(s))
		fmt.Fprintf(&b, `
# Sign-in (Matrix Authentication Service)
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name %[1]s;
    ssl_certificate     /etc/ssl/%[1]s/fullchain.pem;
    ssl_certificate_key /etc/ssl/%[1]s/privkey.pem;

    location / {
        proxy_pass http://%[2]s;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
    }
}
`, mas, MASUpstream(s))
	}
	if CallsEnabled(s) {
		fmt.Fprintf(&b, `
# Calls (LiveKit and its token service). Audio and video don't go through
# nginx: forward %[4]d/TCP and %[5]d/UDP on your router to this server.
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name %[1]s;
    ssl_certificate     /etc/ssl/%[1]s/fullchain.pem;
    ssl_certificate_key /etc/ssl/%[1]s/privkey.pem;

    # The trailing slash strips /livekit/jwt.
    location /livekit/jwt/ {
        proxy_pass http://%[2]s/;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
    }
    location / {
        proxy_pass http://%[3]s;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header Host $host;
        proxy_read_timeout 1h;
        proxy_send_timeout 1h;
    }
}
`, s.Calls.Host(), CallsAuthUpstream(s), LiveKitUpstream(s), s.Calls.TCPPort, s.Calls.UDPPort)
	}
	aiLocation := ""
	if AIEnabled(s) {
		aiLocation = fmt.Sprintf(`
    location ~ %[1]s {
        proxy_pass http://%[2]s;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host %[3]s;
        proxy_http_version 1.1;
        proxy_read_timeout 120s;
    }
`, ai.PathPattern(s.AI), HoneycombUpstream(s), s.AI.Host())
	}
	if AIEnabled(s) && !s.AIShared() {
		fmt.Fprintf(&b, `
# AI access (MCP). Only these paths go to Honeycomb. Keep the Host line as it
# is: Honeycomb uses it to answer with AI access and never its own pages.
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name %[1]s;
    ssl_certificate     /etc/ssl/%[1]s/fullchain.pem;
    ssl_certificate_key /etc/ssl/%[1]s/privkey.pem;
%[2]s    location / {
        return 404;
    }
}
`, s.AI.Host(), aiLocation)
	} else if AIEnabled(s) {
		extra += "\n    # AI access (MCP). Keep the Host line as it is." + aiLocation
	}
	fmt.Fprintf(&b, `
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name %[1]s;
    ssl_certificate     /etc/ssl/%[1]s/fullchain.pem;
    ssl_certificate_key /etc/ssl/%[1]s/privkey.pem;
%[5]s
    location ~ ^(/_matrix|/_synapse/client) {
        proxy_pass http://%[2]s;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
        client_max_body_size %[3]s;
    }

    # Honeycomb's API for apps (bridge logins from Nectar). Logins wait
    # for a QR scan for up to a few minutes.
    location %[6]s {
        proxy_pass http://%[7]s;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
        proxy_read_timeout 10m;
        client_max_body_size 40M;
    }
%[4]s}
`, s.PublicHost(), up, maxBody, extra, masLocation+pushLocation, ClientPath, HoneycombUpstream(s))
	return Config{
		Kind:     "nginx",
		Filename: "honeycomb.conf",
		Text:     b.String(),
		Notes:    "Don't add a trailing slash or URI to proxy_pass: Synapse needs the raw request path. Post-quantum key exchange is automatic when nginx runs with OpenSSL 3.5 or newer. Test with `nginx -t`, then reload.",
	}
}

func traefik(s settings.Settings) Config {
	up := Upstream(s)
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by Honeycomb for %s\n", s.ServerName)
	b.WriteString("# Traefik file provider (dynamic configuration). Set certResolver to your own resolver's name.\n")
	b.WriteString("http:\n  routers:\n")
	fmt.Fprintf(&b, `    honeycomb-matrix:
      rule: "Host(`+"`%s`"+`) && (PathPrefix(`+"`/_matrix`"+`) || PathPrefix(`+"`/_synapse/client`"+`))"
      entryPoints: [websecure]
      service: honeycomb-synapse
      tls:
        certResolver: letsencrypt
`, s.PublicHost())
	fmt.Fprintf(&b, `    honeycomb-wellknown:
      rule: "Host(`+"`%s`"+`) && PathPrefix(`+"`/.well-known/matrix`"+`)"
      entryPoints: [websecure]
      service: honeycomb-wellknown
      tls:
        certResolver: letsencrypt
    honeycomb-client:
      rule: "Host(`+"`%s`"+`) && PathPrefix(`+"`%s`"+`)"
      priority: 1000
      entryPoints: [websecure]
      service: honeycomb-wellknown
      tls:
        certResolver: letsencrypt
`, serverHost(s), s.PublicHost(), ClientPath)
	mas := MASHost(s)
	if mas != "" {
		fmt.Fprintf(&b, `    honeycomb-mas:
      rule: "Host(`+"`%[1]s`"+`)"
      entryPoints: [websecure]
      service: honeycomb-mas
      tls:
        certResolver: letsencrypt
    honeycomb-mas-login:
      rule: "Host(`+"`%[2]s`"+`) && PathRegexp(`+"`%[3]s`"+`)"
      priority: 1000
      entryPoints: [websecure]
      service: honeycomb-mas
      tls:
        certResolver: letsencrypt
`, mas, s.PublicHost(), MASCompatPattern)
	}
	if PushEnabled(s) {
		fmt.Fprintf(&b, `    honeycomb-push:
      rule: "Host(`+"`%s`"+`) && PathPrefix(`+"`/_matrix/push/`"+`)"
      priority: 1000
      entryPoints: [websecure]
      service: honeycomb-sygnal
      tls:
        certResolver: letsencrypt
`, s.PublicHost())
	}
	if AIEnabled(s) {
		// The well-known service is Honeycomb itself.
		fmt.Fprintf(&b, `    honeycomb-ai:
      rule: "Host(`+"`%s`"+`) && PathRegexp(`+"`%s`"+`)"
      entryPoints: [websecure]
      service: honeycomb-wellknown
      tls:
        certResolver: letsencrypt
`, s.AI.Host(), ai.PathPattern(s.AI))
	}
	if CallsEnabled(s) {
		fmt.Fprintf(&b, `    honeycomb-livekit:
      rule: "Host(`+"`%[1]s`"+`)"
      entryPoints: [websecure]
      service: honeycomb-livekit
      tls:
        certResolver: letsencrypt
    honeycomb-lk-jwt:
      rule: "Host(`+"`%[1]s`"+`) && PathPrefix(`+"`/livekit/jwt/`"+`)"
      priority: 1000
      entryPoints: [websecure]
      middlewares: [honeycomb-lk-jwt-strip]
      service: honeycomb-lk-jwt
      tls:
        certResolver: letsencrypt
  middlewares:
    honeycomb-lk-jwt-strip:
      stripPrefix:
        prefixes: ["/livekit/jwt"]
`, s.Calls.Host())
	}
	fmt.Fprintf(&b, `  services:
    honeycomb-synapse:
      loadBalancer:
        servers:
          - url: "http://%s"
    honeycomb-wellknown:
      loadBalancer:
        servers:
          - url: "http://%s"
`, up, HoneycombUpstream(s))
	if PushEnabled(s) {
		fmt.Fprintf(&b, `    honeycomb-sygnal:
      loadBalancer:
        servers:
          - url: "http://%s"
`, SygnalUpstream(s))
	}
	if CallsEnabled(s) {
		fmt.Fprintf(&b, `    honeycomb-livekit:
      loadBalancer:
        servers:
          - url: "http://%s"
    honeycomb-lk-jwt:
      loadBalancer:
        servers:
          - url: "http://%s"
`, LiveKitUpstream(s), CallsAuthUpstream(s))
	}
	if mas != "" {
		fmt.Fprintf(&b, `    honeycomb-mas:
      loadBalancer:
        servers:
          - url: "http://%s"
`, MASUpstream(s))
	}
	return Config{
		Kind:     "traefik",
		Filename: "honeycomb.yml",
		Text:     b.String(),
		Notes:    "Traefik can't return a fixed body, so .well-known requests go to Honeycomb (port 8080), which serves only those two files publicly; the rest of its UI is not routed. Rename websecure if your 443 entrypoint is called something else. Traefik 3.5 and newer use post-quantum key exchange by default.",
	}
}
