// Package proxy generates reverse proxy config for Caddy, nginx and Traefik.
// Honeycomb never runs or edits the user's proxy; it hands them a block to
// paste and checks the result from outside.
package proxy

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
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
	// ByName means the text names containers, so the proxy must share their
	// Docker network.
	ByName bool `json:"byName"`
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

// HoneycombContainer is the name Honeycomb's own container answers to on the
// services' network, whatever it's called in Docker (see stack.ConnectSelf).
const HoneycombContainer = "honeycomb"

// at picks how the proxy reaches a service: its container by name, or the
// port it publishes on the address in the proxy settings. A service that
// publishes no port can only be reached by name.
func at(s settings.Settings, container string, port, hostPort int) string {
	host, _, _ := s.Proxy.HostAddress()
	if host == "" || hostPort == 0 {
		return fmt.Sprintf("%s:%d", container, port)
	}
	return net.JoinHostPort(host, strconv.Itoa(hostPort))
}

// LiveKitUpstream is where the proxy reaches LiveKit's signalling.
func LiveKitUpstream(s settings.Settings) string {
	return at(s, render.LiveKitContainer, render.LiveKitPort, s.Calls.HostPort)
}

// MediaUpstream is where Caddy sends audio and video on a media port, which
// has the same number everywhere because LiveKit tells apps which to use.
func MediaUpstream(s settings.Settings, port int) string {
	return at(s, render.LiveKitContainer, port, port)
}

// CallsAuthUpstream is where the proxy reaches lk-jwt-service.
func CallsAuthUpstream(s settings.Settings) string {
	return at(s, render.CallsAuthContainer, render.CallsAuthPort, s.Calls.AuthHostPort)
}

// Upstream is where the proxy should send Matrix traffic.
func Upstream(s settings.Settings) string {
	hostPort := s.Synapse.HostPort
	if hostPort == 0 {
		// Honeycomb publishes nothing, so a port in the settings is someone's
		// own. Otherwise the published one counts: the two may have drifted.
		_, hostPort, _ = s.Proxy.HostAddress()
	}
	return at(s, render.SynapseContainer, render.SynapsePort, hostPort)
}

// HoneycombUpstream is where the proxy reaches Honeycomb's own web server,
// which serves the .well-known files for proxies that can't.
func HoneycombUpstream(s settings.Settings) string {
	return at(s, HoneycombContainer, 8080, 8080)
}

// ByName reports whether the config names any container, so the proxy has to
// be on the services' Docker network.
func ByName(s settings.Settings) bool {
	ups := []string{Upstream(s), HoneycombUpstream(s)}
	if MASHost(s) != "" {
		ups = append(ups, MASUpstream(s))
	}
	if CallsEnabled(s) {
		ups = append(ups, LiveKitUpstream(s), CallsAuthUpstream(s))
	}
	if PushEnabled(s) {
		ups = append(ups, SygnalUpstream(s))
	}
	return slices.ContainsFunc(ups, isContainer)
}

func isContainer(upstream string) bool {
	host, _, _ := strings.Cut(upstream, ":")
	return host == HoneycombContainer || strings.HasPrefix(host, HoneycombContainer+"-")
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
	return at(s, render.MASContainer, render.MASPort, s.Auth.HostPort)
}

// PushEnabled reports whether the proxy should route push to Sygnal.
func PushEnabled(s settings.Settings) bool { return s.Push.Enabled }

// SygnalUpstream is where the proxy reaches Sygnal.
func SygnalUpstream(s settings.Settings) string {
	return at(s, render.SygnalContainer, render.SygnalPort, s.Push.HostPort)
}

// AIEnabled reports whether the proxy should route AI access.
func AIEnabled(s settings.Settings) bool { return s.AI.Enabled && s.AI.Host() != "" }

// Generate returns config for kind (caddy, nginx or traefik).
func Generate(kind string, s settings.Settings) (Config, error) {
	var c Config
	switch kind {
	case "caddy":
		c = caddy(s)
	case "nginx":
		c = nginx(s)
	case "traefik":
		c = traefik(s)
	default:
		return Config{}, fmt.Errorf("unknown proxy %q", kind)
	}
	c.ByName = ByName(s)
	return c, nil
}

// header starts every config.
func header(s settings.Settings) string {
	h := fmt.Sprintf("# Generated by Honeycomb for %s\n", s.ServerName)
	if ByName(s) {
		h += "# The proxy's container has to be on Honeycomb's Docker network (\"honeycomb\").\n"
	}
	return h
}

// nginxPass is the proxy_pass line for an upstream, with the lines it needs
// first. nginx looks a plain name up once, when it starts: it would keep
// sending to the old address after a container is replaced, and refuse to
// start while one is missing. A variable makes it ask Docker's DNS as it goes.
// strip is a path prefix to take off, or "".
func nginxPass(upstream, strip string) string {
	if !isContainer(upstream) {
		if strip != "" {
			upstream += "/" // the trailing slash strips the location's prefix
		}
		return fmt.Sprintf("proxy_pass http://%s;", upstream)
	}
	lines := []string{"resolver 127.0.0.11 valid=10s;", fmt.Sprintf("set $honeycomb_upstream %s;", upstream)}
	if strip != "" {
		lines = append(lines, fmt.Sprintf("rewrite ^%s(/.*)$ $1 break;", strip))
	}
	return strings.Join(append(lines, "proxy_pass http://$honeycomb_upstream;"), "\n        ")
}

func serverHost(s settings.Settings) string {
	return strings.Split(s.ServerName, ":")[0]
}

// mediaNotes are the comments on what sending calls through caddy-l4 means.
func mediaNotes(s settings.Settings) string {
	return fmt.Sprintf(`# - It doesn't free the ports. Caddy's container has to publish %[1]d/TCP and
#   %[2]d/UDP, and your router forwards them to Caddy.
# - The port numbers have to stay the same all the way: LiveKit tells apps
#   which address and port to use.
# - Calls then depend on Caddy. Reloading or restarting it interrupts a call for
#   a moment, and caddy-l4 warns that updates can still break its config.
`, s.Calls.TCPPort, s.Calls.UDPPort)
}

func caddy(s settings.Settings) Config {
	up := Upstream(s)
	var b strings.Builder
	b.WriteString(header(s))
	if CallsEnabled(s) && s.Calls.MediaProxy {
		fmt.Fprintf(&b, `
# Audio and video for calls, through the caddy-l4 plugin
# (https://github.com/mholt/caddy-l4). A Caddy without it refuses this whole
# file, so check that `+"`caddy list-modules`"+` shows layer4 before you reload.
#
# This has to be the first block in your Caddyfile, and there can be only one
# like it. If yours starts with { already, put the layer4 part inside that.
#
%[1]s{
	layer4 {
		tcp/:%[2]d {
			route {
				proxy tcp/%[3]s
			}
		}
		udp/:%[4]d {
			route {
				proxy udp/%[5]s
			}
		}
	}
}
`, mediaNotes(s), s.Calls.TCPPort, MediaUpstream(s, s.Calls.TCPPort), s.Calls.UDPPort, MediaUpstream(s, s.Calls.UDPPort))
	}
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
		media := "# The layer4 block at the top carries the audio and video.\n"
		if !s.Calls.MediaProxy {
			media = fmt.Sprintf(`# Audio and video don't go through Caddy: forward %d/TCP and %d/UDP on your
# router to this server.
#
# With the caddy-l4 plugin Caddy can carry them too. Turn on "Send audio and
# video through Caddy" on Honeycomb's Calls page and this config gets the block
# for it. Know first:
%s`, s.Calls.TCPPort, s.Calls.UDPPort, mediaNotes(s))
		}
		fmt.Fprintf(&b, `
# Calls (LiveKit and its token service).
%[4]s%[1]s {
	handle_path /livekit/jwt/* {
		reverse_proxy %[2]s
	}
	handle {
		reverse_proxy %[3]s
	}
}
`, s.Calls.Host(), CallsAuthUpstream(s), LiveKitUpstream(s), media)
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
	up := nginxPass(Upstream(s), "")
	maxBody := fmt.Sprintf("%dM", s.Synapse.MaxUploadMB)
	var b strings.Builder
	b.WriteString(header(s))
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
        %s
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header Host $host;
    }
`, nginxPass(SygnalUpstream(s), ""))
	}
	mas := MASHost(s)
	masLocation := ""
	if mas != "" {
		masLocation = fmt.Sprintf(`
    # Logins go to MAS. This must come before the /_matrix location.
    location ~ %s {
        %s
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
    }
`, MASCompatPattern, nginxPass(MASUpstream(s), ""))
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
        %[2]s
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
    }
}
`, mas, nginxPass(MASUpstream(s), ""))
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

    # This takes /livekit/jwt off the path.
    location /livekit/jwt/ {
        %[2]s
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
    }
    location / {
        %[3]s
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header Host $host;
        proxy_read_timeout 1h;
        proxy_send_timeout 1h;
    }
}
`, s.Calls.Host(), nginxPass(CallsAuthUpstream(s), "/livekit/jwt"), nginxPass(LiveKitUpstream(s), ""), s.Calls.TCPPort, s.Calls.UDPPort)
	}
	aiLocation := ""
	if AIEnabled(s) {
		aiLocation = fmt.Sprintf(`
    location ~ %[1]s {
        %[2]s
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host %[3]s;
        proxy_http_version 1.1;
        proxy_read_timeout 120s;
    }
`, ai.PathPattern(s.AI), nginxPass(HoneycombUpstream(s), ""), s.AI.Host())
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
        %[2]s
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
        client_max_body_size %[3]s;
    }

    # Honeycomb's API for apps (bridge logins from Nectar). Logins wait
    # for a QR scan for up to a few minutes.
    location %[6]s {
        %[7]s
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
        proxy_read_timeout 10m;
        client_max_body_size 40M;
    }
%[4]s}
`, s.PublicHost(), up, maxBody, extra, masLocation+pushLocation, ClientPath, nginxPass(HoneycombUpstream(s), ""))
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
	b.WriteString(header(s))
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
