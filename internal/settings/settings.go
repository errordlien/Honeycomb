// Package settings is Honeycomb's own settings file: the simple options the
// UI shows as forms. Every service config is generated from it.
package settings

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// Pinned upstream images. Honeycomb only moves these after testing.
const (
	DefaultSynapseImage  = "matrixdotorg/synapse:v1.167.1"
	DefaultPostgresImage = "postgres:17-alpine"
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

	// Bridges are the bridge instances, in the order they were added.
	Bridges []Bridge `yaml:"bridges" json:"-"`
	// DoublePuppet is the appservice that lets bridges act as you, so your
	// messages sent from the real apps show as you, not a ghost.
	DoublePuppet AppserviceSecrets `yaml:"double_puppet" json:"-"`

	Admin   Admin   `yaml:"admin" json:"-"`
	Secrets Secrets `yaml:"secrets" json:"-"`
}

// Bridge is one bridge instance. Two instances of the same type can run
// side by side under different IDs.
type Bridge struct {
	ID      string `yaml:"id" json:"id"`
	Type    string `yaml:"type" json:"type"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
	// Image overrides the catalogue's pinned image (advanced).
	Image string `yaml:"image,omitempty" json:"image,omitempty"`
	// BotAvatar is the mxc:// URI of the bot avatar Honeycomb uploaded.
	BotAvatar string `yaml:"bot_avatar,omitempty" json:"-"`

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

type Registration struct {
	// Open lets anyone create an account. With RequireToken they need an
	// invite token from the UI.
	Open         bool `yaml:"open" json:"open"`
	RequireToken bool `yaml:"require_token" json:"requireToken"`
}

type Synapse struct {
	Image string `yaml:"image" json:"image"`
	// HostPort publishes Synapse's HTTP listener on the host for the reverse
	// proxy. 0 leaves it unpublished (proxy on the Docker network).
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
	// Upstream is how the proxy reaches Synapse, e.g. 192.168.1.10:8008.
	Upstream string `yaml:"upstream" json:"upstream"`
}

type Host struct {
	// UID/GID the services write files as. Unraid uses 99/100.
	UID int `yaml:"uid" json:"uid"`
	GID int `yaml:"gid" json:"gid"`
}

type Admin struct {
	PasswordHash string `yaml:"password_hash"`
}

type Secrets struct {
	MacaroonKey        string `yaml:"macaroon_secret_key"`
	FormSecret         string `yaml:"form_secret"`
	RegistrationSecret string `yaml:"registration_shared_secret"`
	SessionKey         string `yaml:"session_key"`
}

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
		Secrets: Secrets{
			MacaroonKey:        RandomString(48),
			FormSecret:         RandomString(48),
			RegistrationSecret: RandomString(48),
			SessionKey:         RandomString(48),
		},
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
	switch s.Proxy.Kind {
	case "caddy", "nginx", "traefik", "none":
	default:
		errs = append(errs, fmt.Errorf("unknown proxy %q", s.Proxy.Kind))
	}
	return errors.Join(errs...)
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
	s := Defaults()
	if err := yaml.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", st.path, err)
	}
	st.cur = s
	// Save once so secrets for fields added in newer versions (generated by
	// Defaults) are kept, not regenerated on every start.
	return st, st.save(s)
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
