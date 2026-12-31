package render

import (
	"regexp"
	"sort"
	"strings"

	"github.com/errordlien/honeycomb/internal/settings"
)

// masOwned are the Synapse settings that make it refuse to start once MAS
// handles sign-in (Synapse's MasConfig.check_config_conflicts), with the
// ones that only mean something next to them.
var masOwned = []string{
	"cas_config",
	"enable_3pid_changes",
	"enable_registration",
	"enable_registration_captcha",
	"enable_registration_without_verification",
	"jwt_config",
	"login_via_existing_session",
	"nonrefreshable_access_token_lifetime",
	"oidc_config",
	"oidc_providers",
	"password_config",
	"password_providers",
	"refresh_token_lifetime",
	"refreshable_access_token_lifetime",
	"registration_requires_token",
	"saml2_config",
	"session_lifetime",
	"user_consent",
}

// StripForMAS removes the settings Synapse can't have under MAS from an
// effective config and returns their names.
func StripForMAS(tree map[string]any) []string {
	var out []string
	for _, k := range masOwned {
		if _, ok := tree[k]; ok {
			delete(tree, k)
			out = append(out, k)
		}
	}
	return out
}

// Syn2masConfig is the Synapse config syn2mas reads: the live one, without
// the settings that stop syn2mas but that Synapse loses in the move anyway,
// and with the providers whose accounts MAS takes over, in case Synapse's own
// config no longer mentions them.
func Syn2masConfig(live map[string]any, providers []settings.Provider) map[string]any {
	out := make(map[string]any, len(live))
	for k, v := range live {
		out[k] = v
	}
	for _, k := range []string{"allow_guest_access", "enable_3pid_changes", "enable_registration", "login_via_existing_session"} {
		delete(out, k)
	}
	known := map[string]bool{}
	for _, p := range SynapseProviders(live, "") {
		known[p.SynapseIdpID] = true
	}
	list, _ := live["oidc_providers"].([]any)
	list = append([]any{}, list...)
	for _, p := range providers {
		id := p.SynapseIdpID
		if known[id] || (id != "oidc" && !strings.HasPrefix(id, "oidc-")) {
			continue
		}
		known[id] = true
		list = append(list, map[string]any{"idp_id": strings.TrimPrefix(id, "oidc-"), "issuer": p.Issuer, "client_id": p.ClientID})
	}
	if len(list) > 0 {
		out["oidc_providers"] = list
	}
	return out
}

// SynapseProvider is an OpenID Connect provider from Synapse's own config, as
// the Sign-in page would have it.
type SynapseProvider struct {
	settings.Provider
	// Notes is what couldn't be carried over as it is.
	Notes []string
}

var claimTemplate = regexp.MustCompile(`^\{\{\s*user\.([a-zA-Z0-9_]+)\s*\}\}$`)

// SynapseProviders reads the providers out of an effective Synapse config.
// IDs are the same every time, because they're part of the redirect address.
func SynapseProviders(tree map[string]any, serverName string) []SynapseProvider {
	var out []SynapseProvider
	add := func(v any, legacy bool) {
		c, ok := v.(map[string]any)
		if !ok {
			return
		}
		str := func(m map[string]any, k string) string { s, _ := m[k].(string); return strings.TrimSpace(s) }
		if str(c, "issuer") == "" || str(c, "client_id") == "" {
			return
		}
		if on, isBool := c["enabled"].(bool); legacy && !(isBool && on) {
			return
		}
		// Synapse puts "oidc-" in front, except for "oidc" itself.
		idp := str(c, "idp_id")
		switch idp {
		case "", "oidc":
			idp = "oidc"
		default:
			idp = "oidc-" + idp
		}
		p := SynapseProvider{Provider: settings.Provider{
			ID:            settings.StableULID(serverName + "\n" + idp),
			Enabled:       true,
			Name:          str(c, "idp_name"),
			Issuer:        str(c, "issuer"),
			ClientID:      str(c, "client_id"),
			ClientSecret:  str(c, "client_secret"),
			AuthMethod:    str(c, "client_auth_method"),
			Scope:         "openid profile email",
			UsernameClaim: "preferred_username",
			SynapseIdpID:  idp,
		}}
		if p.Name == "" {
			p.Name = "Single sign-on"
		}
		switch b := strings.ToLower(str(c, "idp_brand")); b {
		case "apple", "google", "facebook", "github", "gitlab", "twitter", "discord":
			p.Brand = b
		}
		p.LinkExisting, _ = c["allow_existing_users"].(bool)
		if l, ok := c["scopes"].([]any); ok {
			var scopes []string
			for _, s := range l {
				if s, ok := s.(string); ok {
					scopes = append(scopes, s)
				}
			}
			if len(scopes) > 0 {
				p.Scope = strings.Join(scopes, " ")
			}
		}
		if p.ClientSecret == "" {
			switch {
			case c["client_secret_path"] != nil:
				p.Notes = append(p.Notes, "Synapse reads the client secret from a file. Paste it here.")
			case c["client_secret_jwt_key"] != nil:
				p.Notes = append(p.Notes, "Synapse signs a client secret with a key, which Honeycomb can't do for MAS yet.")
			case p.AuthMethod == "":
				p.AuthMethod = "none"
			}
		}
		if p.AuthMethod == "" {
			p.AuthMethod = "client_secret_basic"
		}
		mapping, _ := c["user_mapping_provider"].(map[string]any)
		conf, _ := mapping["config"].(map[string]any)
		if t := str(conf, "localpart_template"); t != "" {
			if m := claimTemplate.FindStringSubmatch(t); m != nil {
				p.UsernameClaim = m[1]
			} else {
				p.Notes = append(p.Notes, "Synapse makes usernames with "+t+". Honeycomb can only use a claim as it is, so check \"Username from claim\"; it matters for new people, not for accounts already linked.")
			}
		}
		if s := str(conf, "subject_claim"); (s != "" && s != "sub") || str(conf, "subject_template") != "" {
			p.Notes = append(p.Notes, "Synapse recognises people by something other than the provider's \"sub\" claim, which MAS uses here. Accounts already linked won't be recognised.")
		}
		out = append(out, p)
	}
	add(tree["oidc_config"], true)
	list, _ := tree["oidc_providers"].([]any)
	for _, v := range list {
		add(v, false)
	}
	return out
}

// MatchSynapseProviders fills in the Synapse provider ID of providers that
// have the same issuer as one of Synapse's, so linked accounts stay linked.
// It returns the names of the ones it matched.
func MatchSynapseProviders(providers []settings.Provider, synapse []SynapseProvider) []string {
	used := map[string]bool{}
	for _, p := range providers {
		used[p.SynapseIdpID] = true
	}
	var out []string
	for i := range providers {
		if providers[i].SynapseIdpID != "" {
			continue
		}
		var found []string
		for _, sp := range synapse {
			if !used[sp.SynapseIdpID] && SameIssuer(sp.Issuer, providers[i].Issuer) {
				found = append(found, sp.SynapseIdpID)
			}
		}
		if len(found) == 1 {
			providers[i].SynapseIdpID = found[0]
			used[found[0]] = true
			out = append(out, providers[i].Name)
		}
	}
	sort.Strings(out)
	return out
}

// SameIssuer compares issuers without minding the trailing slash.
func SameIssuer(a, b string) bool {
	return strings.TrimSuffix(strings.TrimSpace(a), "/") == strings.TrimSuffix(strings.TrimSpace(b), "/")
}
