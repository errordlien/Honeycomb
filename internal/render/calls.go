package render

import (
	"fmt"
	"strings"

	"github.com/errordlien/honeycomb/internal/settings"
)

// Calls (MatrixRTC) paths and names. Honeycomb mounts <data>/calls at
// /data in the LiveKit container.
const (
	LiveKitContainer   = "honeycomb-livekit"
	CallsAuthContainer = "honeycomb-lk-jwt"
	LiveKitConfigPath  = "/data/livekit.yaml"
	LiveKitPort        = 7880
	CallsAuthPort      = 8080
	// LiveKitAPIKey names the key pair lk-jwt-service signs tokens with.
	LiveKitAPIKey = "honeycomb"
	// CallsRegistrationFile is lk-jwt-service's appservice registration,
	// next to the bridges' in synapse/appservices.
	CallsRegistrationFile = "lk-jwt-service.yaml"
	CallsAppserviceID     = "lk-jwt-service"
)

// CallsAuthURL is where Synapse and LiveKit reach lk-jwt-service.
func CallsAuthURL() string { return fmt.Sprintf("http://%s:%d", CallsAuthContainer, CallsAuthPort) }

// LiveKitInternalURL is where Honeycomb reaches LiveKit on the Docker network.
func LiveKitInternalURL() string { return fmt.Sprintf("http://%s:%d", LiveKitContainer, LiveKitPort) }

// LiveKitBase is the livekit.yaml Honeycomb generates before Advanced
// overrides. Media uses one TCP and one UDP port (LiveKit's UDP mux), so
// a home router only needs two port forwards.
func LiveKitBase(s settings.Settings) map[string]any {
	c := s.Calls
	rtc := map[string]any{
		"tcp_port":        c.TCPPort,
		"udp_port":        c.UDPPort,
		"use_external_ip": c.NodeIP == "",
	}
	if c.NodeIP != "" {
		rtc["node_ip"] = c.NodeIP
	} else if c.MediaProxy {
		// LiveKit tests the address it finds by reaching itself there, and
		// drops it when Caddy isn't up yet to pass that on.
		rtc["skip_external_ip_validation"] = true
	}
	return map[string]any{
		"port":           LiveKitPort,
		"bind_addresses": []any{"0.0.0.0"},
		"rtc":            rtc,
		"keys":           map[string]any{LiveKitAPIKey: c.Secrets.APISecret},
		// Only lk-jwt-service creates rooms, after checking the caller is
		// in the Matrix room.
		"room": map[string]any{"auto_create": false},
		// The webhook lets lk-jwt-service send a participant's leave event
		// when their app disappears without hanging up.
		"webhook": map[string]any{
			"api_key": LiveKitAPIKey,
			"urls":    []any{CallsAuthURL() + "/sfu_webhook"},
		},
		"logging": map[string]any{"level": "info"},
	}
}

// LiveKitHeader goes at the top of the generated livekit.yaml.
const LiveKitHeader = `# Managed by Honeycomb. Edit this in Honeycomb's Advanced view, where changes
# are rolled back if LiveKit doesn't come back healthy. The address, ports and
# keys are set on the Calls page.
`

// CallsRegistration is lk-jwt-service's appservice registration. Synapse
// forwards /rtc/livekit/* to it (MSC4512) and lets it look up memberships
// (MSC4502). It claims no users and gets no room events.
func CallsRegistration(s settings.Settings) map[string]any {
	return map[string]any{
		"id":               CallsAppserviceID,
		"as_token":         s.Calls.Secrets.ASToken,
		"hs_token":         s.Calls.Secrets.HSToken,
		"sender_localpart": "_lk_jwt_service",
		"namespaces": map[string]any{
			"users": []any{map[string]any{"exclusive": false, "regex": ".*"}},
		},
		"url":                             nil,
		"rate_limited":                    false,
		"io.element.msc4502.scopes":       []any{"urn:matrix:client:io.element.msc4502:rooms:is_joined"},
		"io.element.msc4512.proxy_prefix": "rtc/livekit",
		"io.element.msc4512.proxy_url":    CallsAuthURL(),
	}
}

// CallsAuthEnv is lk-jwt-service's configuration.
func CallsAuthEnv(s settings.Settings) []string {
	c := s.Calls
	env := []string{
		"LIVEKIT_URL=" + c.LiveKitURL(),
		"LIVEKIT_KEY=" + LiveKitAPIKey,
		"LIVEKIT_SECRET=" + c.Secrets.APISecret,
		"LIVEKIT_HS_SERVER_NAME=" + s.ServerName,
		"LIVEKIT_AS_TOKEN=" + c.Secrets.ASToken,
		"LIVEKIT_HS_TOKEN=" + c.Secrets.HSToken,
		// Reach Synapse on the Docker network instead of through .well-known.
		fmt.Sprintf("LIVEKIT_CS_API_URL_OVERRIDES=%s=http://%s:%d", s.ServerName, SynapseContainer, SynapsePort),
		fmt.Sprintf("LIVEKIT_JWT_BIND=:%d", CallsAuthPort),
		// Checks every minute that people with a pending leave event are
		// still connected, in case a webhook was missed.
		"LIVEKIT_SANITY_CHECK_INTERVAL_SECONDS=60",
	}
	if c.RemotePublish {
		env = append(env, "LIVEKIT_REMOTE_CAN_PUBLISH_HOMESERVERS=*")
	}
	return env
}

// RTCFoci is the .well-known/matrix/client entry older clients use to find
// the token service (MSC4143's earlier form). Newer clients ask Synapse's
// /rtc/transports instead; Honeycomb advertises both.
func RTCFoci(s settings.Settings) []any {
	return []any{map[string]any{"type": "livekit", "livekit_service_url": s.Calls.AuthServiceURL()}}
}

// callsSynapse adds what MatrixRTC needs to homeserver.yaml.
func callsSynapse(s settings.Settings, cfg map[string]any) {
	c := s.Calls
	cfg["experimental_features"] = map[string]any{
		"msc3266_enabled": true, // room summaries, for knocking and call previews
		"msc4143_enabled": true, // the unstable /rtc/transports endpoint
		"msc4222_enabled": true, // sync state_after, so clients track call state
		"msc4354_enabled": true, // sticky events, used by newer call memberships
		"msc4502_enabled": true, // membership look-ups for lk-jwt-service
		"msc4512_enabled": true, // forwarding /rtc/livekit/* to lk-jwt-service
	}
	// Delayed events (MSC4140) drop people from a call when their app dies.
	if _, ok := cfg["max_event_delay_duration"]; !ok {
		cfg["max_event_delay_duration"] = "24h"
	}
	// Calls share encryption keys in bursts and send heartbeats.
	cfg["rc_message"] = map[string]any{"per_second": 0.5, "burst_count": 30}
	cfg["rc_delayed_event_mgmt"] = map[string]any{"per_second": 1, "burst_count": 20}
	cfg["matrix_rtc"] = map[string]any{
		"transports": []any{
			map[string]any{"type": "m.livekit", "url": c.LiveKitURL()},
			// The older form, for clients that call lk-jwt-service directly.
			map[string]any{"type": "livekit", "url": c.LiveKitURL(), "livekit_service_url": c.AuthServiceURL()},
		},
		"advertise_msc4195_stable": true,
	}
}

// SynapseContainer is Synapse's name on the Docker network.
const SynapseContainer = "honeycomb-synapse"

// callsHostOK reports whether the calls address is set up well enough to
// put in Synapse's config.
func callsHostOK(s settings.Settings) bool {
	return s.Calls.Enabled && s.Calls.HasSecrets() && strings.TrimSpace(s.Calls.Host()) != ""
}
