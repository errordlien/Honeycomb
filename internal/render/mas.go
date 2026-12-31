package render

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/errordlien/honeycomb/internal/settings"
)

// MAS paths and names. Honeycomb mounts <data>/mas at /data.
const (
	MASContainer  = "honeycomb-mas"
	MASConfigPath = "/data/config.yaml"
	MASPort       = 8080
	MASHealthPort = 8081
	MASDatabase   = "mas"
	MASUser       = "mas"
)

// MASEndpoint is where Synapse and Honeycomb reach MAS on the Docker network.
func MASEndpoint() string { return fmt.Sprintf("http://%s:%d/", MASContainer, MASPort) }

// MASHealthURL is MAS's internal health check.
func MASHealthURL() string { return fmt.Sprintf("http://%s:%d/health", MASContainer, MASHealthPort) }

// HoneycombRedirectPath is where MAS sends admins back after signing in to Honeycomb.
const HoneycombRedirectPath = "api/auth/callback"

// MASBase is the MAS config Honeycomb generates before Advanced overrides.
func MASBase(s settings.Settings) map[string]any {
	a := s.Auth
	oldPasswords := map[string]any{"version": 1, "algorithm": "bcrypt", "unicode_normalization": true}
	if a.Secrets.PasswordPepper != "" {
		oldPasswords["secret"] = a.Secrets.PasswordPepper
	}
	keys := []any{}
	for i, k := range a.Secrets.Keys {
		keys = append(keys, map[string]any{"kid": fmt.Sprintf("honeycomb-%d", i+1), "key": k})
	}
	providers := []any{}
	for _, p := range a.Providers {
		providers = append(providers, masProvider(p))
	}
	cfg := map[string]any{
		"http": map[string]any{
			"public_base": ensureSlash(a.PublicURL),
			"issuer":      ensureSlash(a.PublicURL),
			// The reverse proxy and Synapse reach MAS from private addresses.
			"trusted_proxies": []any{"192.168.0.0/16", "172.16.0.0/12", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.1/8", "fd00::/8", "::1/128"},
			"listeners": []any{
				map[string]any{
					"name":      "web",
					"resources": []any{res("discovery"), res("human"), res("oauth"), res("compat"), res("graphql"), res("assets")},
					"binds":     []any{map[string]any{"address": fmt.Sprintf("0.0.0.0:%d", MASPort)}},
				},
				map[string]any{
					"name":      "internal",
					"resources": []any{res("health")},
					"binds":     []any{map[string]any{"address": fmt.Sprintf("0.0.0.0:%d", MASHealthPort)}},
				},
			},
		},
		"database": map[string]any{
			"uri": fmt.Sprintf("postgresql://%s:%s@%s:5432/%s", MASUser, url.QueryEscape(a.Secrets.DBPassword), PostgresContainer, MASDatabase),
		},
		"secrets": map[string]any{
			"encryption": a.Secrets.Encryption,
			"keys":       keys,
		},
		"matrix": map[string]any{
			"kind":       "synapse",
			"homeserver": s.ServerName,
			"endpoint":   fmt.Sprintf("http://honeycomb-synapse:%d/", SynapsePort),
			"secret":     a.Secrets.MatrixSecret,
		},
		"passwords": map[string]any{
			"enabled": a.Passwords,
			// Version 1 checks passwords moved over from Synapse (bcrypt,
			// NFKC-normalised like Synapse did); new ones use argon2id.
			"schemes": []any{
				oldPasswords,
				map[string]any{"version": 2, "algorithm": "argon2id"},
			},
			"minimum_complexity": 3,
		},
		"account": map[string]any{
			"password_registration_enabled":        a.Passwords && s.Registration.Open,
			"password_registration_email_required": false,
			"password_registration_token_required": s.Registration.RequireToken,
			"password_change_allowed":              a.Passwords,
			// No email is set up yet, so reset links couldn't be sent.
			"password_recovery_enabled": false,
		},
		"email":           map[string]any{"transport": "blackhole"},
		"upstream_oauth2": map[string]any{"providers": providers},
	}
	if a.HoneycombURL != "" && a.Secrets.ClientID != "" {
		cfg["clients"] = []any{map[string]any{
			"client_id":          a.Secrets.ClientID,
			"client_auth_method": "client_secret_basic",
			"client_name":        "Honeycomb",
			"client_uri":         ensureSlash(a.HoneycombURL),
			"client_secret":      a.Secrets.ClientSecret,
			"redirect_uris":      []any{ensureSlash(a.HoneycombURL) + HoneycombRedirectPath},
		}}
	}
	return cfg
}

func res(name string) map[string]any { return map[string]any{"name": name} }

func masProvider(p settings.Provider) map[string]any {
	claim := func(name string) string { return "{{ user." + name + " }}" }
	conflict := "fail"
	if p.LinkExisting {
		conflict = "add"
	}
	out := map[string]any{
		"id":                         p.ID,
		"enabled":                    p.Enabled,
		"human_name":                 p.Name,
		"issuer":                     p.Issuer,
		"client_id":                  p.ClientID,
		"token_endpoint_auth_method": p.AuthMethod,
		"scope":                      p.Scope,
		"discovery_mode":             "oidc",
		"pkce_method":                "auto",
		"claims_imports": map[string]any{
			"localpart": map[string]any{
				"action":      "require",
				"template":    claim(p.UsernameClaim),
				"on_conflict": conflict,
			},
			"displayname": map[string]any{"action": "suggest", "template": claim("name")},
			"email":       map[string]any{"action": "suggest", "template": claim("email")},
		},
	}
	if p.AuthMethod != "none" {
		out["client_secret"] = p.ClientSecret
	}
	if b := strings.ToLower(p.Brand); b != "" {
		out["brand_name"] = b
	}
	if p.SynapseIdpID != "" {
		out["synapse_idp_id"] = p.SynapseIdpID
	}
	return out
}

// MASHeader goes at the top of the generated MAS config.
const MASHeader = `# Managed by Honeycomb. Edit this in Honeycomb's Advanced view, where changes
# are checked with mas-cli and rolled back if MAS doesn't come back healthy.
# Sign-in providers are managed on the Sign-in page.
`
