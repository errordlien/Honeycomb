package bridges

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// Port is the appservice port every bridge listens on inside its container.
const Port = 29318

// ContainerName is the Docker container (and network alias) for an instance.
func ContainerName(id string) string { return "honeycomb-bridge-" + id }

// DatabaseName and DatabaseUser are the PostgreSQL database and role an
// instance owns.
func DatabaseName(id string) string { return "bridge_" + id }
func DatabaseUser(id string) string { return "bridge_" + id }

// Address is where Synapse and Honeycomb reach the bridge.
func Address(id string) string { return fmt.Sprintf("http://%s:%d", ContainerName(id), Port) }

// WeChatDir is where the WeChat bridge keeps its session, inside its folder.
const WeChatDir = "wechat"

// SynapseAddress is where bridges reach Synapse on the Docker network.
const SynapseAddress = "http://honeycomb-synapse:8008"

// Base builds a bridge's config: the bridge's own example config (generated
// by its binary, so every option the version supports is present) with
// Honeycomb's wiring and Nectar's preset on top.
//
// primary is true for the first instance of a type, which keeps the bridge's
// default user ID prefix (e.g. whatsapp_). Further instances use the
// instance ID as prefix so their ghosts don't collide.
func Base(example map[string]any, s settings.Settings, b settings.Bridge, primary bool) map[string]any {
	if t, _ := Lookup(b.Type); t.Framework != BridgeV2 {
		return oldBase(t.Framework, example, s, b, primary)
	}
	cfg := yamlx.Clone(example).(map[string]any)
	set := func(path string, v any) { setPath(cfg, path, v) }
	// setIfPresent only touches options this bridge version has, so the
	// preset works across bridges and versions.
	setIfPresent := func(path string, v any) {
		if _, ok := getPath(cfg, path); ok {
			setPath(cfg, path, v)
		}
	}

	set("homeserver.address", SynapseAddress)
	set("homeserver.domain", s.ServerName)
	set("homeserver.software", "standard")

	set("appservice.address", Address(b.ID))
	set("appservice.public_address", nil)
	set("appservice.hostname", "0.0.0.0")
	set("appservice.port", Port)
	set("appservice.id", b.ASID())
	set("appservice.as_token", b.Secrets.ASToken)
	set("appservice.hs_token", b.Secrets.HSToken)
	if b.BotAvatar != "" {
		set("appservice.bot.avatar", b.BotAvatar)
		setIfPresent("network.note_to_self_avatar", b.BotAvatar)
	}
	if !primary {
		set("appservice.username_template", b.ID+"_{{.}}")
		set("appservice.bot.username", b.ID+"bot")
	}
	if b.UsernameTemplate != "" {
		set("appservice.username_template", b.UsernameTemplate)
	}
	if b.BotUsername != "" {
		set("appservice.bot.username", b.BotUsername)
	}

	set("database.type", "postgres")
	set("database.uri", fmt.Sprintf("postgres://%s:%s@honeycomb-postgres/%s?sslmode=disable",
		DatabaseUser(b.ID), b.Secrets.DBPassword, DatabaseName(b.ID)))

	perms := map[string]any{"*": "relay", s.ServerName: "user"}
	if s.AdminUser != "" {
		perms[s.AdminUser] = "admin"
	}
	set("bridge.permissions", perms)

	set("provisioning.shared_secret", b.Secrets.Provisioning)
	setIfPresent("provisioning.allow_matrix_auth", true)

	// Double puppeting through Honeycomb's shared appservice: messages you
	// send from the phone apps show as you in Matrix, not as a ghost.
	set("double_puppet.servers", map[string]any{})
	set("double_puppet.allow_discovery", false)
	set("double_puppet.secrets", map[string]any{s.ServerName: "as_token:" + s.DoublePuppet.ASToken})

	set("encryption.allow", true)
	set("encryption.default", true)
	set("encryption.require", false)
	set("encryption.pickle_key", b.Secrets.PickleKey)
	// MSC4190 makes the bridge create its encryption devices through the
	// appservice API. It's required once MAS handles sign-in and works
	// without it too (Synapse 1.141+), so it's always on.
	setIfPresent("encryption.msc4190", true)

	// Nectar's preset: contact merging matches people across networks by
	// phone number, which only works when bridges publish it on ghosts.
	setIfPresent("matrix.ghost_extra_profile_info", true)
	setIfPresent("bridge.phone_numbers_in_profile", true)
	setIfPresent("backfill.enabled", true)
	setIfPresent("bridge.personal_filtering_spaces", true)

	// Honeycomb tells people about lost logins itself, so the bridge's bot
	// doesn't need to as well.
	if !s.Alerts.Off {
		setIfPresent("bridge.bridge_status_notices", "none")
	}

	// WeChat's session files, which backups leave out.
	setIfPresent("network.agent_wechat.data_dir", "/data/"+WeChatDir)

	// Secrets the bridge would otherwise generate and write back. Derived
	// from the instance's own secret so the config stays the same every
	// time it is rendered.
	for _, p := range []string{"public_media.signing_key", "direct_media.server_key"} {
		if v, ok := getPath(cfg, p); ok && v == "generate" {
			sum := sha256.Sum256([]byte(b.Secrets.Provisioning + ":" + p))
			set(p, hex.EncodeToString(sum[:]))
		}
	}

	set("logging", stdoutLogging())
	return cfg
}

// UsernamePrefix returns the ghost prefix from a config's username_template,
// e.g. "whatsapp_" from "whatsapp_{{.}}".
func UsernamePrefix(cfg map[string]any) (string, error) {
	path, tmpl := UsernameTemplate(cfg)
	prefix, ok := cutTemplate(tmpl)
	if !ok || prefix == "" {
		return "", fmt.Errorf("%s %q must contain {{.}} after a prefix", path, tmpl)
	}
	return prefix, nil
}

// BotUsername returns the bridge bot's username.
func BotUsername(cfg map[string]any) string {
	v, ok := getPath(cfg, "appservice.bot.username")
	if !ok {
		v, _ = getPath(cfg, "appservice.bot_username")
	}
	s, _ := v.(string)
	return s
}

// Registration builds the appservice registration Synapse loads for a
// bridge, matching what the bridge's own -g flag generates.
func Registration(cfg map[string]any, s settings.Settings, b settings.Bridge) (map[string]any, error) {
	prefix, err := UsernamePrefix(cfg)
	if err != nil {
		return nil, err
	}
	bot := BotUsername(cfg)
	if bot == "" {
		return nil, fmt.Errorf("appservice.bot.username is empty")
	}
	domain := regexp.QuoteMeta(s.ServerName)
	return map[string]any{
		"id":               b.ASID(),
		"url":              Address(b.ID),
		"as_token":         b.Secrets.ASToken,
		"hs_token":         b.Secrets.HSToken,
		"sender_localpart": b.Secrets.SenderLocalpart,
		"rate_limited":     false,
		"namespaces": map[string]any{
			"users": []any{
				map[string]any{"regex": "^@" + bot + ":" + domain + "$", "exclusive": true},
				map[string]any{"regex": "^@" + regexp.QuoteMeta(prefix) + ".+:" + domain + "$", "exclusive": true},
			},
		},
		"de.sorunome.msc2409.push_ephemeral": true,
		"receive_ephemeral":                  true,
	}, nil
}

// DoublePuppetRegistration is the shared appservice that lets bridges log in
// as real users. It has no URL, so Synapse never sends it events.
func DoublePuppetRegistration(s settings.Settings) map[string]any {
	return map[string]any{
		"id":               "doublepuppet",
		"url":              nil,
		"as_token":         s.DoublePuppet.ASToken,
		"hs_token":         s.DoublePuppet.HSToken,
		"sender_localpart": s.DoublePuppet.SenderLocalpart,
		"rate_limited":     false,
		"namespaces": map[string]any{
			"users": []any{map[string]any{"regex": "@.*:" + regexp.QuoteMeta(s.ServerName), "exclusive": false}},
		},
	}
}

// Guard checks an edited bridge config for changes that would disconnect
// it from Honeycomb.
func Guard(s settings.Settings, b settings.Bridge, cfg map[string]any) (errs, warnings []string) {
	t, _ := Lookup(b.Type)
	must := t.Framework.wiring(s, b)
	if _, ok := getPath(cfg, "network.agent_wechat"); ok {
		if v, _ := getPath(cfg, "network.agent_wechat.data_dir"); v != "/data/"+WeChatDir {
			errs = append(errs, "network.agent_wechat.data_dir must stay as Honeycomb set it; it keeps the WeChat login out of backups.")
		}
	}
	for path, want := range must {
		got, _ := getPath(cfg, path)
		if !yamlx.Equal(got, want) {
			errs = append(errs, fmt.Sprintf("%s must stay as Honeycomb set it; it links the bridge to Synapse and the Honeycomb UI.", path))
		}
	}
	if _, err := UsernamePrefix(cfg); err != nil {
		errs = append(errs, err.Error())
	}
	if v, _ := getPath(cfg, "matrix.ghost_extra_profile_info"); v == false {
		warnings = append(warnings, "ghost_extra_profile_info is off, so Nectar can't merge this network's contacts by phone number.")
	}
	if v, _ := getPath(cfg, "encryption.allow"); v == false && t.Framework == BridgeV2 {
		warnings = append(warnings, "Encryption is off; bridged chats will be unencrypted on your server.")
	}
	msc4190, encrypted := "encryption.msc4190", "encryption.allow"
	if t.Framework != BridgeV2 {
		msc4190, encrypted = "bridge.encryption.msc4190", "bridge.encryption.allow"
		if _, ok := getPath(cfg, msc4190); !ok {
			if v, _ := getPath(cfg, encrypted); v == true {
				errs = append(errs, encrypted+" can't be turned on: this version of the bridge doesn't have msc4190, which it needs to encrypt chats once sign-in goes through MAS.")
			}
		}
	}
	if v, ok := getPath(cfg, msc4190); ok && v == false && s.Auth.Enabled {
		errs = append(errs, msc4190+" must stay on while sign-in goes through MAS, or the bridge can't create its encryption device.")
	}
	return errs, warnings
}

func getPath(m map[string]any, path string) (any, bool) {
	parts := strings.Split(path, ".")
	cur := any(m)
	for _, p := range parts {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = mm[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func setPath(m map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	cur := m
	for _, p := range parts[:len(parts)-1] {
		next, ok := cur[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[p] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = v
}
