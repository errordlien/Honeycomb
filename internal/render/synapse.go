// Package render turns Honeycomb settings into the config files each
// service reads.
package render

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/errordlien/honeycomb/internal/settings"
)

// Paths inside the Synapse container. Honeycomb mounts the host's
// <data>/synapse directory at /data.
const (
	SynapseConfigPath  = "/data/homeserver.yaml"
	SynapseLogConfig   = "/data/log.config"
	SynapseSigningKey  = "/data/signing.key"
	SynapseMediaStore  = "/data/media_store"
	SynapsePort        = 8008
	PostgresContainer  = "honeycomb-postgres"
	PostgresUser       = "synapse"
	PostgresDatabase   = "synapse"
	ScheduledSendLimit = "30d"
	// AppserviceDir holds bridge registrations, under Synapse's /data.
	AppserviceDir = "appservices"
)

// SynapseBase is the homeserver.yaml Honeycomb generates before any
// Advanced-view overrides are layered on.
func SynapseBase(s settings.Settings) map[string]any {
	resources := []any{"client"}
	if s.Synapse.Federation {
		resources = append(resources, "federation")
	}
	cfg := map[string]any{
		"server_name":    s.ServerName,
		"public_baseurl": ensureSlash(s.PublicBaseURL),
		"pid_file":       "/data/homeserver.pid",
		"listeners": []any{map[string]any{
			"port":           SynapsePort,
			"tls":            false,
			"type":           "http",
			"x_forwarded":    true,
			"bind_addresses": []any{"0.0.0.0"},
			"resources": []any{map[string]any{
				"names":    resources,
				"compress": false,
			}},
		}},
		"database": map[string]any{
			"name": "psycopg2",
			"args": map[string]any{
				"user":     PostgresUser,
				"password": s.Postgres.Password,
				"dbname":   PostgresDatabase,
				"host":     PostgresContainer,
				"port":     5432,
				"cp_min":   5,
				"cp_max":   10,
			},
		},
		"log_config":                  SynapseLogConfig,
		"media_store_path":            SynapseMediaStore,
		"signing_key_path":            SynapseSigningKey,
		"report_stats":                false,
		"macaroon_secret_key":         s.Secrets.MacaroonKey,
		"form_secret":                 s.Secrets.FormSecret,
		"registration_shared_secret":  s.Secrets.RegistrationSecret,
		"trusted_key_servers":         []any{map[string]any{"server_name": "matrix.org"}},
		"suppress_key_server_warning": true,
		// Synapse's own server .well-known always points at server_name:443,
		// which is only right without delegation. With a matrix. subdomain,
		// Honeycomb serves the delegation file itself.
		"serve_server_wellknown":      !s.Delegated(),
		"enable_registration":         s.Registration.Open,
		"registration_requires_token": s.Registration.RequireToken,
		"max_upload_size":             fmt.Sprintf("%dM", s.Synapse.MaxUploadMB),
		"presence":                    map[string]any{"enabled": s.Synapse.Presence},
		"url_preview_enabled":         s.Synapse.URLPreviews,
	}
	if s.Auth.Enabled {
		// MAS owns accounts, passwords and sign-up from here on.
		delete(cfg, "enable_registration")
		delete(cfg, "registration_requires_token")
		cfg["matrix_authentication_service"] = map[string]any{
			"enabled":  true,
			"endpoint": MASEndpoint(),
			"secret":   s.Auth.Secrets.MatrixSecret,
		}
	} else if s.Registration.Open && !s.Registration.RequireToken {
		// Synapse refuses to start with open sign-up and no verification
		// unless told explicitly. The UI warns about spam before this.
		cfg["enable_registration_without_verification"] = true
	}
	if s.Synapse.URLPreviews {
		cfg["url_preview_ip_range_blacklist"] = previewBlacklist()
	}
	if !s.Synapse.Federation {
		cfg["federation_domain_whitelist"] = []any{}
		cfg["trusted_key_servers"] = []any{}
	}
	if s.Synapse.ScheduledSend {
		// MSC4140 delayed events, used by Nectar's send-later.
		cfg["max_event_delay_duration"] = ScheduledSendLimit
	}
	if callsHostOK(s) {
		callsSynapse(s, cfg)
	}
	if s.Synapse.AdminContact != "" {
		cfg["admin_contact"] = s.Synapse.AdminContact
	}
	if files := AppserviceFiles(s); len(files) > 0 {
		cfg["app_service_config_files"] = files
	}
	return cfg
}

// SynapseLogConfigYAML sends Synapse's logs to stdout so `docker logs` and
// the Honeycomb log viewer see them.
const SynapseLogConfigYAML = `# Managed by Honeycomb.
version: 1
formatters:
  precise:
    format: '%(asctime)s - %(name)s - %(lineno)d - %(levelname)s - %(request)s - %(message)s'
handlers:
  console:
    class: logging.StreamHandler
    formatter: precise
loggers:
  synapse.storage.SQL:
    level: INFO
root:
  level: INFO
  handlers: [console]
disable_existing_loggers: false
`

// NewSigningKey returns a fresh Synapse signing key file ("ed25519 a_XXXX <seed>").
func NewSigningKey() (string, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	id := strings.ToLower(settings.RandomString(4))
	id = strings.NewReplacer("-", "x", "_", "y").Replace(id)
	seed := base64.RawStdEncoding.EncodeToString(priv.Seed())
	return fmt.Sprintf("ed25519 a_%s %s\n", id, seed), nil
}

// SynapseHeader goes at the top of the generated homeserver.yaml.
const SynapseHeader = `# Managed by Honeycomb. Changes made directly to this file are overwritten.
# Edit it in the Honeycomb web UI under Advanced instead, where your changes
# are validated, kept across updates, and can be rolled back.
`

func ensureSlash(u string) string {
	if strings.HasSuffix(u, "/") {
		return u
	}
	return u + "/"
}

func previewBlacklist() []any {
	return []any{
		"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
		"100.64.0.0/10", "192.0.0.0/24", "169.254.0.0/16", "192.88.99.0/24",
		"198.18.0.0/15", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
		"224.0.0.0/4", "::1/128", "fe80::/10", "fc00::/7", "2001:db8::/32",
		"ff00::/8", "fec0::/10",
	}
}

// AppserviceFiles lists the registration files of the enabled bridges, plus
// the shared double-puppet appservice when bridges or AI access need it, plus
// lk-jwt-service when calls are on and Swarm when the assistant is.
func AppserviceFiles(s settings.Settings) []any {
	var files []any
	if s.NeedsDoublePuppet() {
		files = append(files, "/data/"+AppserviceDir+"/doublepuppet.yaml")
	}
	for _, b := range s.EnabledBridges() {
		files = append(files, "/data/"+AppserviceDir+"/"+b.ID+".yaml")
	}
	if callsHostOK(s) {
		files = append(files, "/data/"+AppserviceDir+"/"+CallsRegistrationFile)
	}
	if s.Swarm.Enabled && s.Swarm.Used() {
		files = append(files, "/data/"+AppserviceDir+"/"+SwarmRegistrationFile)
	}
	return files
}
