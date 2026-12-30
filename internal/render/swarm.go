package render

import (
	"fmt"
	"strings"

	"github.com/errordlien/honeycomb/internal/settings"
)

// Swarm, the assistant.
const (
	SwarmContainer        = "honeycomb-swarm"
	SwarmPort             = 8095
	SwarmRegistrationFile = "swarm.yaml"
	SwarmAppserviceID     = "swarm"
)

// SwarmURL is where Synapse and Honeycomb reach Swarm.
func SwarmURL() string { return fmt.Sprintf("http://%s:%d", SwarmContainer, SwarmPort) }

// SwarmRegistration gives Swarm its one account, and the events of the chats
// that account is in. It can't act as anyone else.
func SwarmRegistration(s settings.Settings) map[string]any {
	return map[string]any{
		"id":               SwarmAppserviceID,
		"url":              SwarmURL(),
		"as_token":         s.Swarm.Secrets.ASToken,
		"hs_token":         s.Swarm.Secrets.HSToken,
		"sender_localpart": s.Swarm.Bot,
		"rate_limited":     false,
		"namespaces": map[string]any{
			"users":   []any{map[string]any{"exclusive": true, "regex": regexpQuote("@" + s.Swarm.Bot + ":" + s.ServerName)}},
			"aliases": []any{},
			"rooms":   []any{},
		},
	}
}

// regexpQuote escapes the only special character these names can have.
func regexpQuote(s string) string { return strings.ReplaceAll(s, ".", `\.`) }

// SwarmEnv is Swarm's configuration. tz is Honeycomb's own time zone, for
// people whose zone Swarm doesn't know yet.
func SwarmEnv(s settings.Settings, tz string) []string {
	w := s.Swarm
	env := []string{
		"SWARM_SERVER_NAME=" + s.ServerName,
		"SWARM_PUBLIC_URL=" + s.PublicBaseURL,
		fmt.Sprintf("SWARM_SYNAPSE_URL=http://%s:%d", SynapseContainer, SynapsePort),
		"SWARM_AS_TOKEN=" + w.Secrets.ASToken,
		"SWARM_HS_TOKEN=" + w.Secrets.HSToken,
		"SWARM_ADMIN_TOKEN=" + w.Secrets.Admin,
		"SWARM_KEY=" + w.Secrets.Key,
		"SWARM_BOT=" + w.Bot,
		fmt.Sprintf("SWARM_PORT=%d", SwarmPort),
		fmt.Sprintf("UID=%d", s.Host.UID),
		fmt.Sprintf("GID=%d", s.Host.GID),
	}
	if s.Auth.Enabled {
		env = append(env, "SWARM_MAS_URL="+MASEndpoint())
	}
	if w.HomeNetwork {
		env = append(env, "SWARM_HOME_NETWORK=1")
	}
	if tz != "" {
		env = append(env, "TZ="+tz)
	}
	return env
}
