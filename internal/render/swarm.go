package render

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strconv"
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

// firstEncrypted is the first Swarm 0.1.x whose chats are encrypted. Those
// before it act as the registration's sender, so they need that to be theirs.
const firstEncrypted = 6

var oldSwarmRe = regexp.MustCompile(`^ghcr\.io/errordlien/swarm:0\.1\.(\d+)$`)

// SwarmSender is the account that stands for the service itself, which nobody
// uses. Synapse gives that one no encryption keys, so the assistant's has to be
// another. The name can't be guessed, as the service could act as whoever had it.
func SwarmSender(s settings.Settings) string {
	if m := oldSwarmRe.FindStringSubmatch(s.Swarm.Image); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n < firstEncrypted {
			return s.Swarm.Bot
		}
	}
	return fmt.Sprintf("swarm-%x", sha256.Sum256([]byte("sender\n"+s.Swarm.Secrets.ASToken)))[:30]
}

// SwarmRegistration gives Swarm its one account, and the events of the chats
// that account is in. It can't act as anyone else.
func SwarmRegistration(s settings.Settings) map[string]any {
	return map[string]any{
		"id":               SwarmAppserviceID,
		"url":              SwarmURL(),
		"as_token":         s.Swarm.Secrets.ASToken,
		"hs_token":         s.Swarm.Secrets.HSToken,
		"sender_localpart": SwarmSender(s),
		"rate_limited":     false,
		// Lets it have an encryption device without signing in, which MAS needs.
		"io.element.msc4190": true,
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
		"SWARM_HONEYCOMB_URL=http://honeycomb:8080",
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
	if s.Push.Enabled {
		// For waking phones with the Swarm app, which has the same Firebase project as Nectar.
		env = append(env, "SWARM_PUSH_URL="+SygnalURL())
	}
	if w.HomeNetwork {
		env = append(env, "SWARM_HOME_NETWORK=1")
	}
	if tz != "" {
		env = append(env, "TZ="+tz)
	}
	return env
}
