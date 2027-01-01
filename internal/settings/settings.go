// Package settings is Honeycomb's own settings file: the simple options the
// UI shows as forms. Every service config is generated from it.
package settings

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/errordlien/honeycomb/internal/images"
)

// Pinned upstream images. Honeycomb only moves these after testing.
var (
	DefaultSynapseImage  = images.Get("synapse")
	DefaultPostgresImage = images.Get("postgres")
	DefaultMASImage      = images.Get("mas")
	DefaultSygnalImage   = images.Get("sygnal")
	// Calls: LiveKit (the media server) and lk-jwt-service, which hands
	// out LiveKit tokens for Synapse.
	DefaultLiveKitImage   = images.Get("livekit")
	DefaultCallsAuthImage = images.Get("lk-jwt")
	// Swarm, the assistant.
	DefaultSwarmImage  = images.Get("swarm")
	DefaultSearchImage = images.Get("searxng")
)

const (
	DefaultMASHostPort   = 8090
	DefaultSygnalPort    = 5005
	DefaultCallsHostPort = 7880
	DefaultCallsAuthPort = 8092
	DefaultCallsTCPPort  = 7881
	DefaultCallsUDPPort  = 7882
	// NectarPushAppID is the app ID Nectar registers its pusher with.
	NectarPushAppID = "app.nectar.android.fcm"
)

// Settings is persisted as honeycomb.yaml in the data directory.
type Settings struct {
	Version       int  `yaml:"version" json:"-"`
	SetupComplete bool `yaml:"setup_complete" json:"setupComplete"`

	// ServerName is the part after the colon in user IDs (@you:example.com).
	// It can never change once users exist.
	ServerName string `yaml:"server_name" json:"serverName"`
	// PublicBaseURL is where clients reach Synapse, e.g. https://matrix.example.com/.
	PublicBaseURL string `yaml:"public_baseurl" json:"publicBaseUrl"`

	// AdminUser is the Matrix ID that gets admin rights in every bridge and
	// is used for bridge logins from the UI, e.g. @you:example.com.
	AdminUser string `yaml:"admin_user" json:"adminUser"`

	Registration Registration `yaml:"registration" json:"registration"`
	Synapse      Synapse      `yaml:"synapse" json:"synapse"`
	Postgres     Postgres     `yaml:"postgres" json:"postgres"`
	Proxy        Proxy        `yaml:"proxy" json:"proxy"`
	Host         Host         `yaml:"host" json:"host"`
	// Auth is sign-in through Matrix Authentication Service (MAS).
	Auth Auth `yaml:"auth" json:"-"`
	// Push is Sygnal, the push gateway that wakes Nectar through Firebase.
	Push Push `yaml:"push" json:"-"`
	// Calls is Matrix voice and video calling and screen sharing (MatrixRTC).
	Calls Calls `yaml:"calls" json:"-"`

	// AI lets people connect AI assistants to their own chats (MCP).
	AI AI `yaml:"ai" json:"-"`

	// Swarm gives everyone an always-on assistant to chat with.
	Swarm Swarm `yaml:"swarm" json:"-"`
	// Tools are what people's AI apps, such as Swarm, can do here.
	Tools Tools `yaml:"tools" json:"-"`

	// Alerts tell people when a bridge signs them out or stops working.
	Alerts Alerts `yaml:"alerts,omitempty" json:"-"`

	// Recovery restarts bridges that stop working.
	Recovery Recovery `yaml:"recovery,omitempty" json:"-"`

	// Backup is where and when Honeycomb backs itself up.
	Backup Backup `yaml:"backup" json:"-"`

	// Bridges are the bridge instances, in the order they were added.
	Bridges []Bridge `yaml:"bridges" json:"-"`
	// BridgesChecked is when Honeycomb last did its daily look for new bridge
	// versions to move to (RFC 3339).
	BridgesChecked string `yaml:"bridges_checked,omitempty" json:"-"`
	// DoublePuppet is the appservice that lets bridges act as you, so your
	// messages sent from the real apps show as you, not a ghost.
	DoublePuppet AppserviceSecrets `yaml:"double_puppet" json:"-"`

	Admin   Admin   `yaml:"admin" json:"-"`
	Secrets Secrets `yaml:"secrets" json:"-"`
}

// Swarm runs the Swarm assistant: one Matrix account that each person has
// their own private chat with.
type Swarm struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`
	Image   string `yaml:"image" json:"image"`
	// Bot is the assistant's name before the colon. It can't change once the
	// assistant has been on, because people's chats are with that account.
	Bot string `yaml:"bot" json:"bot"`
	// HomeNetwork lets assistants connect to other machines at home, such as
	// a computer that runs models.
	HomeNetwork bool `yaml:"home_network" json:"homeNetwork"`

	Secrets SwarmSecrets `yaml:"secrets" json:"-"`
}

// SwarmSecrets connect Swarm to Synapse and to Honeycomb. Key encrypts what
// it saves about people: losing it loses all of that.
type SwarmSecrets struct {
	ASToken string `yaml:"as_token"`
	HSToken string `yaml:"hs_token"`
	Admin   string `yaml:"admin"`
	Key     string `yaml:"key"`
}

// NewSwarmSecrets makes fresh secrets for Swarm.
func NewSwarmSecrets() SwarmSecrets {
	return SwarmSecrets{ASToken: RandomString(64), HSToken: RandomString(64), Admin: RandomString(64), Key: RandomString(64)}
}

// Used reports whether Swarm has been on at least once.
func (w Swarm) Used() bool { return w.Secrets.Key != "" }

// SwarmBotID is the assistant's Matrix ID.
func (s *Settings) SwarmBotID() string { return "@" + s.Swarm.Bot + ":" + s.ServerName }

var swarmBotRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func (w Swarm) validate() []error {
	if !swarmBotRe.MatchString(w.Bot) || w.Bot == ServiceLocalpart {
		return []error{fmt.Errorf("the assistant's name %q can only have small letters, digits and . _ -", w.Bot)}
	}
	return nil
}

// Tools are services for the models people chat with in their own apps.
type Tools struct {
	// Sandbox runs code in throwaway containers.
	Sandbox bool `yaml:"sandbox"`
	// SandboxImage is the one that was downloaded last, to clean up after.
	SandboxImage string `yaml:"sandbox_image,omitempty"`
	// SandboxInternet lets runs reach the sites the person allowed them.
	SandboxInternet bool `yaml:"sandbox_internet,omitempty"`
	// SandboxWindows offers a Windows Server for code that needs one, once it's
	// installed.
	SandboxWindows bool `yaml:"sandbox_windows,omitempty"`
	// WindowsImage is the one that was downloaded last, to clean up after.
	WindowsImage string `yaml:"windows_image,omitempty"`
	// Browser runs a web browser for each person whose app asks for one.
	Browser bool `yaml:"browser,omitempty"`
	// BrowserImage is the one that was downloaded last, to clean up after.
	BrowserImage string `yaml:"browser_image,omitempty"`
	// Search is web search through SearXNG.
	Search       bool   `yaml:"search"`
	SearchImage  string `yaml:"search_image"`
	SearchSecret string `yaml:"search_secret"`
	// SearchURL is a SearXNG the admin runs already. Honeycomb runs its own
	// when it's empty.
	SearchURL string `yaml:"search_url,omitempty"`
}

// RunsSearch reports whether Honeycomb runs a SearXNG itself.
func (t Tools) RunsSearch() bool { return t.Search && t.SearchURL == "" }

// Alerts are on unless they're turned off.
type Alerts struct {
	Off bool `yaml:"off,omitempty"`
}

// Recovery is on unless it's turned off.
type Recovery struct {
	Off bool `yaml:"off,omitempty"`
}

// Bridge is one bridge instance. Two instances of the same type can run
// side by side under different IDs.
type Bridge struct {
	ID      string `yaml:"id" json:"id"`
	Type    string `yaml:"type" json:"type"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
	// Image is the image the bridge runs. It moves to newer versions by
	// itself, after a backup, unless Pinned is set.
	Image  string `yaml:"image,omitempty" json:"image,omitempty"`
	Pinned bool   `yaml:"pinned,omitempty" json:"pinned"`
	// FailedImage is a newer version that didn't start here. It isn't tried
	// again by itself.
	FailedImage string `yaml:"failed_image,omitempty" json:"-"`
	// BotAvatar is the mxc:// URI of the bot avatar Honeycomb uploaded.
	BotAvatar string `yaml:"bot_avatar,omitempty" json:"-"`
	// Imported bridges keep the names they had on the old server, because
	// Synapse's rooms and users already use them.
	AppserviceID     string `yaml:"appservice_id,omitempty" json:"-"`
	UsernameTemplate string `yaml:"username_template,omitempty" json:"-"`
	BotUsername      string `yaml:"bot_username,omitempty" json:"-"`

	Secrets BridgeSecrets `yaml:"secrets" json:"-"`
}

type AppserviceSecrets struct {
	ASToken         string `yaml:"as_token"`
	HSToken         string `yaml:"hs_token"`
	SenderLocalpart string `yaml:"sender_localpart"`
}

type BridgeSecrets struct {
	AppserviceSecrets `yaml:",inline"`
	Provisioning      string `yaml:"provisioning"`
	DBPassword        string `yaml:"db_password"`
	PickleKey         string `yaml:"pickle_key"`
}

// NewAppserviceSecrets returns fresh tokens for an appservice registration.
func NewAppserviceSecrets() AppserviceSecrets {
	return AppserviceSecrets{ASToken: RandomString(64), HSToken: RandomString(64), SenderLocalpart: RandomString(32)}
}

// NewBridgeSecrets returns fresh secrets for a new bridge instance.
func NewBridgeSecrets() BridgeSecrets {
	return BridgeSecrets{
		AppserviceSecrets: NewAppserviceSecrets(),
		Provisioning:      RandomString(48),
		DBPassword:        RandomString(32),
		PickleKey:         RandomString(48),
	}
}

// ASID is the appservice ID Synapse knows the bridge by.
func (b Bridge) ASID() string {
	if b.AppserviceID != "" {
		return b.AppserviceID
	}
	return b.ID
}

// Bridge returns the instance with the given ID.
func (s *Settings) Bridge(id string) (*Bridge, bool) {
	for i := range s.Bridges {
		if s.Bridges[i].ID == id {
			return &s.Bridges[i], true
		}
	}
	return nil, false
}

// EnabledBridges lists the bridges that should be running.
func (s *Settings) EnabledBridges() []Bridge {
	var out []Bridge
	for _, b := range s.Bridges {
		if b.Enabled {
			out = append(out, b)
		}
	}
	return out
}

// AI is the MCP endpoint that lets AI assistants read and answer a person's
// own chats, with an API key that person made.
type AI struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// PublicURL is the address assistants connect to: a path on the Matrix
	// address, e.g. https://matrix.example.com/ai/, or a host of its own.
	// Honeycomb answers it with AI access only, never with its own web UI.
	PublicURL string `yaml:"public_url" json:"publicUrl"`
}

// Host is the host part of PublicURL, or "".
func (a AI) Host() string { return hostOf(a.PublicURL) }

// Path is the path part of PublicURL without a slash at the end, or "".
func (a AI) Path() string {
	u, err := url.Parse(a.PublicURL)
	if err != nil {
		return ""
	}
	return strings.TrimRight(u.Path, "/")
}

// Base is PublicURL without a slash at the end, or "".
func (a AI) Base() string {
	if a.Host() == "" {
		return ""
	}
	return "https://" + a.Host() + a.Path()
}

// MCPURL is the address people give their assistant, or "".
func (a AI) MCPURL() string {
	if a.Host() == "" {
		return ""
	}
	return a.Base() + "/mcp"
}

// MetadataURL describes the MCP endpoint. Its own path comes after the
// well-known part (RFC 9728).
func (a AI) MetadataURL() string {
	return "https://" + a.Host() + "/.well-known/oauth-protected-resource" + a.Path() + "/mcp"
}

// AIShared reports whether AI access is a path on the Matrix address.
func (s *Settings) AIShared() bool {
	return s.AI.Path() != "" && s.AI.Host() == hostOf(s.PublicBaseURL)
}

func hostOf(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

// NeedsDoublePuppet reports whether Synapse needs the shared appservice that
// can sign in as local users: for bridges, and for AI access while Synapse
// still handles sign-in itself (with MAS, mas-cli issues those sessions). AI
// access keeps it while it's off, so that turning it off never has to wait
// for Synapse to restart.
func (s *Settings) NeedsDoublePuppet() bool {
	return len(s.EnabledBridges()) > 0 || (s.AI.PublicURL != "" && !s.Auth.Enabled)
}

func (s *Settings) validateAI() []error {
	if s.AI.PublicURL == "" {
		if s.AI.Enabled {
			return []error{errors.New("the AI address is required")}
		}
		return nil
	}
	u, err := url.Parse(s.AI.PublicURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || !hostnameRe.MatchString(strings.ToLower(u.Host)) {
		return []error{fmt.Errorf("AI address %q should look like https://matrix.example.com/ai/ or https://ai.example.com/", s.AI.PublicURL)}
	}
	if path := s.AI.Path(); path != "" && !aiPathRe.MatchString(path) {
		return []error{fmt.Errorf("the path in the AI address can only have letters, numbers, - and _, like /ai; %q doesn't work", path)}
	} else if first := strings.Split(path+"/", "/")[1]; first == "_matrix" || first == "_synapse" || first == "_honeycomb" {
		return []error{fmt.Errorf("Matrix already uses /%s; pick another path for the AI address, like /ai", first)}
	}
	// Other services can have the host once AI access is off.
	if what := s.AIHostTaken(); what != "" && s.AI.Enabled {
		if s.AI.Host() == hostOf(s.PublicBaseURL) {
			return []error{fmt.Errorf("%s is already %s. Add a path to share the Matrix address, like https://%[1]s/ai/", s.AI.Host(), what)}
		}
		return []error{fmt.Errorf("%s is already %s. Use a path on the Matrix address, or a host of its own", s.AI.Host(), what)}
	}
	return nil
}

var hostnameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

var aiPathRe = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)

// AIHostTaken says what else uses the AI host, or "". The host answers
// nothing but AI requests, so sharing it would cut that service off. A path on the Matrix address is
// the exception.
func (s *Settings) AIHostTaken() string {
	taken := map[string]string{
		"your server name":      strings.ToLower(strings.Split(s.ServerName, ":")[0]),
		"the Matrix address":    hostOf(s.PublicBaseURL),
		"the sign-in address":   hostOf(s.Auth.PublicURL),
		"the Honeycomb address": hostOf(s.Auth.HoneycombURL),
		"the calls address":     hostOf(s.Calls.PublicURL),
	}
	if s.AIShared() {
		// The server name can be the same host.
		delete(taken, "your server name")
		delete(taken, "the Matrix address")
	}
	for what, host := range taken {
		if host != "" && host == s.AI.Host() {
			return what
		}
	}
	return ""
}

type Registration struct {
	// Open lets anyone create an account. With RequireToken they need an
	// invite token from the UI.
	Open         bool `yaml:"open" json:"open"`
	RequireToken bool `yaml:"require_token" json:"requireToken"`
}

// Auth hands every login to MAS, which signs people in with a local
// password or an outside OpenID Connect provider such as Authentik.
type Auth struct {
	// Enabled is one-way: once accounts live in MAS, Synapse can't take
	// them back.
	Enabled bool `yaml:"enabled" json:"enabled"`
	// PublicURL is where browsers reach MAS, e.g. https://auth.example.com/.
	PublicURL string `yaml:"public_url" json:"publicUrl"`
	Image     string `yaml:"image" json:"image"`
	// HostPort publishes MAS on the host for the reverse proxy.
	HostPort int `yaml:"host_port" json:"hostPort"`
	// Passwords lets people sign in with a password kept in MAS. Off means
	// outside providers only.
	Passwords bool       `yaml:"passwords" json:"passwords"`
	Providers []Provider `yaml:"providers" json:"providers"`
	// HoneycombURL is the address of this web UI, used as the redirect
	// address when admins sign in to Honeycomb through MAS.
	HoneycombURL string `yaml:"honeycomb_url" json:"honeycombUrl"`

	Secrets MASSecrets `yaml:"secrets" json:"-"`
}

// Push runs Sygnal. The Firebase service account key is a file next to
// Sygnal's config; only what it says about itself is kept here.
type Push struct {
	Enabled  bool   `yaml:"enabled" json:"enabled"`
	Image    string `yaml:"image" json:"image"`
	HostPort int    `yaml:"host_port" json:"hostPort"`
	AppID    string `yaml:"app_id" json:"appId"`
	// ProjectID and ClientEmail come from the uploaded key.
	ProjectID   string `yaml:"project_id" json:"projectId"`
	ClientEmail string `yaml:"client_email" json:"clientEmail"`
}

// Calls runs a LiveKit media server and lk-jwt-service, so Matrix rooms can
// have voice and video calls and screen sharing (MatrixRTC, as used by
// Element Call and Nectar). Bridged chats can't use it.
type Calls struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// PublicURL is where clients reach LiveKit and its token service, e.g.
	// https://rtc.example.com/. Clients connect to it as wss://.
	PublicURL    string `yaml:"public_url" json:"publicUrl"`
	LiveKitImage string `yaml:"livekit_image" json:"livekitImage"`
	AuthImage    string `yaml:"auth_image" json:"authImage"`
	// HostPort and AuthHostPort publish LiveKit's signalling and the token
	// service on the host for the reverse proxy. 0 means Docker network only.
	HostPort     int `yaml:"host_port" json:"hostPort"`
	AuthHostPort int `yaml:"auth_host_port" json:"authHostPort"`
	// TCPPort and UDPPort carry the audio and video. The router forwards
	// them straight to LiveKit, unless MediaProxy is on.
	TCPPort int `yaml:"tcp_port" json:"tcpPort"`
	UDPPort int `yaml:"udp_port" json:"udpPort"`
	// MediaProxy sends the audio and video through Caddy too, which needs its
	// caddy-l4 plugin. Caddy then has the media ports, so LiveKit doesn't
	// open them unless Caddy reaches it at the server's address.
	MediaProxy bool `yaml:"media_proxy,omitempty" json:"mediaProxy"`
	// NodeIP is the public IP LiveKit tells clients to send media to.
	// Empty means LiveKit finds it itself over STUN.
	NodeIP string `yaml:"node_ip" json:"nodeIp"`
	// LocalProxyIP is the LAN address of the reverse proxy. lk-jwt-service
	// calls LiveKit at the public calls address, so when this server can't
	// reach its own domain (no NAT loopback) it's pointed here instead.
	LocalProxyIP string `yaml:"local_proxy_ip" json:"localProxyIp"`
	// RemotePublish lets people on other homeservers send audio and video
	// through this server, not only watch and listen.
	RemotePublish bool `yaml:"remote_publish" json:"remotePublish"`

	Secrets CallsSecrets `yaml:"secrets" json:"-"`
}

// CallsSecrets are the LiveKit API secret and the appservice tokens that
// connect lk-jwt-service to Synapse.
type CallsSecrets struct {
	APISecret string `yaml:"api_secret"`
	ASToken   string `yaml:"as_token"`
	HSToken   string `yaml:"hs_token"`
}

// NewCallsSecrets makes fresh secrets for the calls services.
func NewCallsSecrets() CallsSecrets {
	return CallsSecrets{APISecret: RandomString(48), ASToken: RandomString(48), HSToken: RandomString(48)}
}

// HasSecrets reports whether calls have been set up at least once.
func (c Calls) HasSecrets() bool { return c.Secrets.APISecret != "" }

// Host is the host part of PublicURL, or "".
func (c Calls) Host() string {
	u, err := url.Parse(c.PublicURL)
	if err != nil || c.PublicURL == "" {
		return ""
	}
	return u.Hostname()
}

// LiveKitURL is the WebSocket address clients and lk-jwt-service use.
// It must be the same string everywhere it appears.
func (c Calls) LiveKitURL() string {
	if c.Host() == "" {
		return ""
	}
	u, _ := url.Parse(c.PublicURL)
	return "wss://" + u.Host
}

// AuthServiceURL is the public address of lk-jwt-service, for clients that
// still call it directly (MSC4195's older form, the .well-known rtc_foci).
func (c Calls) AuthServiceURL() string {
	if c.Host() == "" {
		return ""
	}
	u, _ := url.Parse(c.PublicURL)
	return "https://" + u.Host + "/livekit/jwt"
}

func (c Calls) validate() []error {
	var errs []error
	if c.PublicURL != "" {
		if u, err := url.Parse(c.PublicURL); err != nil || u.Scheme != "https" || u.Host == "" || (u.Path != "" && u.Path != "/") {
			errs = append(errs, fmt.Errorf("calls address %q should look like https://rtc.example.com/", c.PublicURL))
		}
	} else if c.Enabled {
		errs = append(errs, errors.New("calls address is required"))
	}
	for name, p := range map[string]int{"calls host port": c.HostPort, "calls token service host port": c.AuthHostPort} {
		if p < 0 || p > 65535 {
			errs = append(errs, fmt.Errorf("%s must be between 0 and 65535", name))
		}
	}
	for name, p := range map[string]int{"calls TCP media port": c.TCPPort, "calls UDP media port": c.UDPPort} {
		if p < 1024 || p > 65535 {
			errs = append(errs, fmt.Errorf("%s must be between 1024 and 65535", name))
		}
	}
	if c.TCPPort != 0 && (c.TCPPort == c.HostPort || c.TCPPort == c.AuthHostPort) {
		errs = append(errs, errors.New("the calls TCP media port can't be the same as a host port"))
	}
	if c.HostPort != 0 && c.HostPort == c.AuthHostPort {
		errs = append(errs, errors.New("LiveKit and the token service need different host ports"))
	}
	if c.NodeIP != "" && net.ParseIP(c.NodeIP) == nil {
		errs = append(errs, fmt.Errorf("public IP %q isn't an IP address", c.NodeIP))
	}
	if c.LocalProxyIP != "" && net.ParseIP(c.LocalProxyIP) == nil {
		errs = append(errs, fmt.Errorf("proxy address %q isn't an IP address", c.LocalProxyIP))
	}
	return errs
}

// Provider is an outside OpenID Connect provider people can sign in with.
type Provider struct {
	// ID is a ULID. MAS uses it in the callback address, so it never changes.
	ID      string `yaml:"id" json:"id"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
	Name    string `yaml:"name" json:"name"`
	// Brand picks the button icon in MAS: authentik isn't one, so only
	// apple, google, facebook, github, gitlab, twitter or discord matter.
	Brand        string `yaml:"brand,omitempty" json:"brand"`
	Issuer       string `yaml:"issuer" json:"issuer"`
	ClientID     string `yaml:"client_id" json:"clientId"`
	ClientSecret string `yaml:"client_secret" json:"-"`
	// AuthMethod is client_secret_basic, client_secret_post or none.
	AuthMethod string `yaml:"auth_method" json:"authMethod"`
	Scope      string `yaml:"scope" json:"scope"`
	// UsernameClaim is the claim that becomes the Matrix username.
	UsernameClaim string `yaml:"username_claim" json:"usernameClaim"`
	// LinkExisting signs a provider account into an existing Matrix account
	// with the same username. Only safe when the provider controls usernames.
	LinkExisting bool `yaml:"link_existing" json:"linkExisting"`
	// SynapseIdpID is the idp_id this provider had in Synapse's own
	// oidc_providers, so accounts linked there stay linked after migration.
	SynapseIdpID string `yaml:"synapse_idp_id,omitempty" json:"synapseIdpId"`
}

type MASSecrets struct {
	Encryption   string   `yaml:"encryption"`
	Keys         []string `yaml:"keys"`
	MatrixSecret string   `yaml:"matrix_secret"`
	DBPassword   string   `yaml:"db_password"`
	// PasswordPepper is password_config.pepper from an imported Synapse.
	// Its password hashes can't be checked without it.
	PasswordPepper string `yaml:"password_pepper,omitempty"`
	// Honeycomb's own OAuth client in MAS, for admin sign-in.
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
}

// Provider returns the provider with the given ID.
func (a *Auth) Provider(id string) (*Provider, bool) {
	for i := range a.Providers {
		if a.Providers[i].ID == id {
			return &a.Providers[i], true
		}
	}
	return nil, false
}

type Synapse struct {
	Image string `yaml:"image" json:"image"`
	// HostPort is the port on the host for Synapse's HTTP listener, when the
	// proxy settings call for one (see Proxy.Publish). 0 never publishes it.
	HostPort      int  `yaml:"host_port" json:"hostPort"`
	MaxUploadMB   int  `yaml:"max_upload_mb" json:"maxUploadMb"`
	Federation    bool `yaml:"federation" json:"federation"`
	URLPreviews   bool `yaml:"url_previews" json:"urlPreviews"`
	Presence      bool `yaml:"presence" json:"presence"`
	ScheduledSend bool `yaml:"scheduled_send" json:"scheduledSend"`
	// AdminContact is shown to users on errors, e.g. mailto:you@example.com.
	AdminContact string `yaml:"admin_contact" json:"adminContact"`
}

type Postgres struct {
	Image    string `yaml:"image" json:"image"`
	Password string `yaml:"password" json:"-"`
}

type Proxy struct {
	// Kind is caddy, nginx, traefik or none.
	Kind string `yaml:"kind" json:"kind"`
	// Upstream is the server's address when the proxy goes through the
	// ports the services publish, e.g. 192.168.1.10. A port after it only
	// counts when Synapse publishes none. Empty means the proxy is on Honeycomb's Docker network and
	// reaches the containers by name.
	Upstream string `yaml:"upstream" json:"upstream"`
	// KeepPorts leaves the services' web ports open on this machine although
	// the proxy settings give no server address. Installs from before those
	// ports depended on the address start with it on, because their proxy may
	// be using them; nothing turns it on again.
	KeepPorts bool `yaml:"keep_ports" json:"keepPorts"`
	// Trusted is the proxy's address as Honeycomb sees it (several are
	// separated by commas; ranges like 172.18.0.0/16 work). Only requests
	// from there are believed about whose behalf they come on.
	Trusted string `yaml:"trusted,omitempty" json:"trusted"`
}

var hostRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9._-]*[a-zA-Z0-9])?$`)

// HostAddress splits Upstream into the server's address and Synapse's port
// there (0 when it isn't given). The address is empty when the proxy reaches
// the containers by name, which is also what naming Synapse's own container
// means.
func (p Proxy) HostAddress() (host string, port int, err error) {
	up := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(p.Upstream), "http://"), "/")
	if up == "" {
		return "", 0, nil
	}
	host = strings.Trim(up, "[]")
	if _, err := netip.ParseAddr(host); err != nil {
		if h, ps, err := net.SplitHostPort(up); err == nil {
			n, err := strconv.Atoi(ps)
			if err != nil || n < 1 || n > 65535 {
				return "", 0, fmt.Errorf("%q isn't a port", ps)
			}
			host, port = h, n
		}
		if _, err := netip.ParseAddr(host); err != nil && !hostRe.MatchString(host) {
			return "", 0, fmt.Errorf("%q should look like 192.168.1.10", p.Upstream)
		}
	}
	if host == "honeycomb-synapse" {
		return "", 0, nil
	}
	return host, port, nil
}

// Publish is the port a service's web address gets on this machine: hostPort
// when the proxy goes through the server's address, and otherwise 0, for none.
func (p Proxy) Publish(hostPort int) int {
	if host, _, _ := p.HostAddress(); host == "" && !p.KeepPorts {
		return 0
	}
	return hostPort
}

// TrustedPrefixes parses Trusted.
func (p Proxy) TrustedPrefixes() ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.FieldsFunc(p.Trusted, func(r rune) bool { return r == ',' || r == ' ' }) {
		pre, err := netip.ParsePrefix(f)
		if err != nil {
			addr, err2 := netip.ParseAddr(f)
			if err2 != nil {
				return nil, fmt.Errorf("%q isn't an IP address or range", f)
			}
			pre = netip.PrefixFrom(addr, addr.BitLen())
		}
		if pre.Bits() == 0 {
			return nil, fmt.Errorf("%q would trust everyone", f)
		}
		out = append(out, pre.Masked())
	}
	return out, nil
}

type Host struct {
	// UID/GID the services write files as. Unraid uses 99/100.
	UID int `yaml:"uid" json:"uid"`
	GID int `yaml:"gid" json:"gid"`
}

// Backup: Honeycomb dumps its databases and packs its data folder (and,
// if chosen, the uploads) into a folder on the host.
type Backup struct {
	// Folder is a host path. Empty means "backups" in the data folder.
	Folder string `yaml:"folder" json:"folder"`
	// Schedule is off, daily or weekly (Sundays).
	Schedule string `yaml:"schedule" json:"schedule"`
	// Hour is the local hour scheduled backups start, 0-23.
	Hour int `yaml:"hour" json:"hour"`
	// Keep is how many backups to keep; older ones are deleted.
	Keep int `yaml:"keep" json:"keep"`
	// Media includes uploaded files, which can be large.
	Media bool `yaml:"media" json:"media"`
	// Password encrypts new backups when set. The page never gets it back.
	Password string `yaml:"password,omitempty" json:"-"`
	// LastRun and LastError describe the most recent backup.
	LastRun   string `yaml:"last_run,omitempty" json:"lastRun"`
	LastError string `yaml:"last_error,omitempty" json:"lastError"`
}

var backupSchedules = map[string]bool{"off": true, "daily": true, "weekly": true}

// Validate checks the options on the Backups page.
func (b Backup) Validate() error {
	var errs []error
	if b.Folder != "" && !filepath.IsAbs(b.Folder) {
		errs = append(errs, fmt.Errorf("the backup folder %q must be a full path on this machine, like /mnt/user/backups/honeycomb", b.Folder))
	}
	if !backupSchedules[b.Schedule] {
		errs = append(errs, fmt.Errorf("unknown schedule %q", b.Schedule))
	}
	if b.Hour < 0 || b.Hour > 23 {
		errs = append(errs, errors.New("the hour must be between 0 and 23"))
	}
	if b.Keep < 1 || b.Keep > 365 {
		errs = append(errs, errors.New("keep between 1 and 365 backups"))
	}
	return errors.Join(errs...)
}

type Admin struct {
	PasswordHash string `yaml:"password_hash"`
	// MatrixUser and MatrixSubject (MAS's permanent ID) are the Matrix
	// account that opens the admin side. Linking it takes the admin
	// password once, so nobody gets in by registering the name first.
	MatrixUser    string `yaml:"matrix_user,omitempty"`
	MatrixSubject string `yaml:"matrix_subject,omitempty"`
}

type Secrets struct {
	MacaroonKey        string `yaml:"macaroon_secret_key"`
	FormSecret         string `yaml:"form_secret"`
	RegistrationSecret string `yaml:"registration_shared_secret"`
	SessionKey         string `yaml:"session_key"`
	// ServicePassword and ServiceToken belong to Honeycomb's own Synapse
	// admin account (ServiceLocalpart), which the Users and Usage pages
	// use for Synapse's admin API. The token is replaced when it stops working.
	ServicePassword string `yaml:"service_password,omitempty"`
	ServiceToken    string `yaml:"service_token,omitempty"`
}

// ServiceLocalpart is Honeycomb's own admin account on Synapse. It's hidden
// from the Users page.
const ServiceLocalpart = "honeycomb-service"

// Defaults returns settings for a brand-new instance, with fresh secrets.
func Defaults() *Settings {
	return &Settings{
		Version: 1,
		Registration: Registration{
			Open:         false,
			RequireToken: true,
		},
		Synapse: Synapse{
			Image:         DefaultSynapseImage,
			HostPort:      8008,
			MaxUploadMB:   100,
			Federation:    true,
			URLPreviews:   true,
			Presence:      true,
			ScheduledSend: true,
		},
		Postgres:     Postgres{Image: DefaultPostgresImage, Password: RandomString(32)},
		DoublePuppet: NewAppserviceSecrets(),
		Proxy:        Proxy{Kind: "caddy"},
		Host:         Host{UID: 99, GID: 100},
		Auth:         Auth{Image: DefaultMASImage, HostPort: DefaultMASHostPort, Passwords: true},
		Push:         Push{Image: DefaultSygnalImage, HostPort: DefaultSygnalPort, AppID: NectarPushAppID},
		Calls:        DefaultCalls(),
		Swarm:        Swarm{Image: DefaultSwarmImage, Bot: "swarm"},
		Tools:        Tools{SearchImage: DefaultSearchImage, SearchSecret: RandomString(48)},
		Backup:       Backup{Schedule: "daily", Hour: 3, Keep: 7},
		Secrets: Secrets{
			MacaroonKey:        RandomString(48),
			FormSecret:         RandomString(48),
			RegistrationSecret: RandomString(48),
			SessionKey:         RandomString(48),
		},
	}
}

// DefaultCalls is the calls setup before anyone changes it.
func DefaultCalls() Calls {
	return Calls{
		LiveKitImage: DefaultLiveKitImage, AuthImage: DefaultCallsAuthImage,
		HostPort: DefaultCallsHostPort, AuthHostPort: DefaultCallsAuthPort,
		TCPPort: DefaultCallsTCPPort, UDPPort: DefaultCallsUDPPort,
	}
}

// RandomString returns n URL-safe random characters.
func RandomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)[:n]
}

var serverNameRe = regexp.MustCompile(`^[a-zA-Z0-9.-]+(:[0-9]{1,5})?$`)

// Validate checks the options a person can type in the UI.
func (s *Settings) Validate() error {
	var errs []error
	if s.ServerName == "" {
		errs = append(errs, errors.New("server name is required"))
	} else if !serverNameRe.MatchString(s.ServerName) || !strings.Contains(s.ServerName, ".") {
		errs = append(errs, fmt.Errorf("server name %q should be a domain like example.com", s.ServerName))
	}
	if s.PublicBaseURL == "" {
		errs = append(errs, errors.New("public address is required"))
	} else if u, err := url.Parse(s.PublicBaseURL); err != nil || u.Scheme != "https" || u.Host == "" {
		errs = append(errs, fmt.Errorf("public address %q should look like https://matrix.example.com/", s.PublicBaseURL))
	}
	if s.Synapse.MaxUploadMB < 1 || s.Synapse.MaxUploadMB > 10240 {
		errs = append(errs, errors.New("max upload size should be between 1 MB and 10 GB"))
	}
	if s.Synapse.HostPort < 0 || s.Synapse.HostPort > 65535 {
		errs = append(errs, errors.New("host port must be between 0 and 65535"))
	}
	if s.AdminUser != "" && !strings.HasSuffix(s.AdminUser, ":"+s.ServerName) {
		errs = append(errs, fmt.Errorf("your Matrix ID %q should look like @you:%s", s.AdminUser, s.ServerName))
	} else if s.AdminUser != "" && !strings.HasPrefix(s.AdminUser, "@") {
		errs = append(errs, fmt.Errorf("your Matrix ID %q should start with @", s.AdminUser))
	}
	errs = append(errs, s.Auth.validate()...)
	if s.Push.HostPort < 0 || s.Push.HostPort > 65535 {
		errs = append(errs, errors.New("push host port must be between 0 and 65535"))
	}
	if !appIDRe.MatchString(s.Push.AppID) {
		errs = append(errs, fmt.Errorf("push app ID %q should look like app.nectar.android.fcm", s.Push.AppID))
	}
	errs = append(errs, s.Calls.validate()...)
	errs = append(errs, s.validateAI()...)
	errs = append(errs, s.Swarm.validate()...)
	switch s.Proxy.Kind {
	case "caddy", "nginx", "traefik", "none":
	default:
		errs = append(errs, fmt.Errorf("unknown proxy %q", s.Proxy.Kind))
	}
	if s.Calls.Enabled && s.Calls.MediaProxy && s.Proxy.Kind != "caddy" {
		errs = append(errs, errors.New("audio and video go through Caddy, so the reverse proxy has to be Caddy: turn that off on the Calls page first"))
	}
	if _, _, err := s.Proxy.HostAddress(); err != nil {
		errs = append(errs, fmt.Errorf("the server's address for the proxy: %w", err))
	}
	if _, err := s.Proxy.TrustedPrefixes(); err != nil {
		errs = append(errs, fmt.Errorf("the proxy's address: %w", err))
	}
	return errors.Join(errs...)
}

func (a Auth) validate() []error {
	var errs []error
	if a.PublicURL != "" {
		if u, err := url.Parse(a.PublicURL); err != nil || u.Scheme != "https" || u.Host == "" || (u.Path != "" && u.Path != "/") {
			errs = append(errs, fmt.Errorf("sign-in address %q should look like https://auth.example.com/", a.PublicURL))
		}
	} else if a.Enabled {
		errs = append(errs, errors.New("sign-in address is required"))
	}
	if a.HoneycombURL != "" {
		if u, err := url.Parse(a.HoneycombURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, fmt.Errorf("Honeycomb address %q should look like https://honeycomb.example.com/", a.HoneycombURL))
		}
	}
	if a.HostPort < 0 || a.HostPort > 65535 {
		errs = append(errs, errors.New("sign-in host port must be between 0 and 65535"))
	}
	enabled := 0
	for _, p := range a.Providers {
		if p.Enabled {
			enabled++
		}
		if err := p.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	if a.Enabled && !a.Passwords && enabled == 0 {
		errs = append(errs, errors.New("turn on passwords or at least one provider, or nobody can sign in"))
	}
	return errs
}

var appIDRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

var claimRe = regexp.MustCompile(`^[a-zA-Z0-9_.:-]+$`)

// Validate checks a provider's fields.
func (p Provider) Validate() error {
	var errs []error
	if !IsULID(p.ID) {
		errs = append(errs, fmt.Errorf("provider id %q isn't a ULID", p.ID))
	}
	if strings.TrimSpace(p.Name) == "" {
		errs = append(errs, errors.New("give the provider a name; it's shown on the sign-in button"))
	}
	if u, err := url.Parse(p.Issuer); err != nil || u.Scheme != "https" || u.Host == "" {
		errs = append(errs, fmt.Errorf("issuer %q should be the provider's https address, e.g. https://auth.example.com/application/o/matrix/", p.Issuer))
	}
	if p.ClientID == "" {
		errs = append(errs, errors.New("client ID is required"))
	}
	switch p.AuthMethod {
	case "client_secret_basic", "client_secret_post":
		if p.ClientSecret == "" {
			errs = append(errs, errors.New("client secret is required for "+p.AuthMethod))
		}
	case "none":
	default:
		errs = append(errs, fmt.Errorf("unknown client authentication %q", p.AuthMethod))
	}
	if !strings.Contains(" "+p.Scope+" ", " openid ") {
		errs = append(errs, errors.New("scope must include openid"))
	}
	if !claimRe.MatchString(p.UsernameClaim) {
		errs = append(errs, fmt.Errorf("username claim %q should be a claim name like preferred_username", p.UsernameClaim))
	}
	if p.SynapseIdpID != "" && !claimRe.MatchString(p.SynapseIdpID) {
		errs = append(errs, fmt.Errorf("Synapse provider id %q has unexpected characters", p.SynapseIdpID))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("provider %s: %w", p.Name, err)
	}
	return nil
}

// PublicHost is the host part of PublicBaseURL.
func (s *Settings) PublicHost() string {
	u, err := url.Parse(s.PublicBaseURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Delegated reports whether clients and servers reach the homeserver on a
// different host than the server name, which needs .well-known files.
func (s *Settings) Delegated() bool {
	return !strings.EqualFold(s.PublicHost(), strings.Split(s.ServerName, ":")[0])
}

// Store loads and saves settings atomically.
type Store struct {
	path string
	mu   sync.RWMutex
	cur  *Settings
}

// Open loads honeycomb.yaml from dir, or starts from defaults when there is none.
func Open(dir string) (*Store, error) {
	st := &Store{path: filepath.Join(dir, "honeycomb.yaml")}
	data, err := os.ReadFile(st.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		st.cur = Defaults()
		return st, st.save(st.cur)
	case err != nil:
		return nil, err
	}
	s, err := parse(data)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", st.path, err)
	}
	st.cur = s
	// Save once so secrets for fields added in newer versions (generated by
	// Defaults) are kept, not regenerated on every start.
	return st, st.save(s)
}

// parse reads honeycomb.yaml, with defaults for what it leaves out.
func parse(data []byte) (*Settings, error) {
	s := Defaults()
	if err := yaml.Unmarshal(data, s); err != nil {
		return nil, err
	}
	var old struct {
		Proxy struct {
			KeepPorts *bool `yaml:"keep_ports"`
		} `yaml:"proxy"`
	}
	if err := yaml.Unmarshal(data, &old); err != nil {
		return nil, err
	}
	if host, _, _ := s.Proxy.HostAddress(); old.Proxy.KeepPorts == nil && s.SetupComplete && host == "" {
		s.Proxy.KeepPorts = true
	}
	return s, nil
}

// Reload reads honeycomb.yaml again, after a restore replaced it.
func (st *Store) Reload() error {
	data, err := os.ReadFile(st.path)
	if err != nil {
		return err
	}
	s, err := parse(data)
	if err != nil {
		return fmt.Errorf("reading %s: %w", st.path, err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.cur = s
	return st.save(s)
}

// Get returns a copy of the current settings.
func (st *Store) Get() Settings {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return *st.cur
}

// Update applies fn to a copy and saves it if fn returns nil.
func (st *Store) Update(fn func(*Settings) error) (Settings, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	next := *st.cur
	if err := fn(&next); err != nil {
		return *st.cur, err
	}
	if err := st.save(&next); err != nil {
		return *st.cur, err
	}
	st.cur = &next
	return next, nil
}

func (st *Store) save(s *Settings) error {
	data, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	header := []byte("# Honeycomb settings. Change these in the web UI.\n")
	return WriteFileAtomic(st.path, append(header, data...), 0o600)
}

// WriteFileAtomic writes via a temp file and rename so a crash never leaves
// a half-written config behind.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
