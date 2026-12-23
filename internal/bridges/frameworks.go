package bridges

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// Framework is what a bridge is built on. Nearly all of them use mautrix's
// current one, bridgev2. The two that haven't been rewritten yet keep their
// settings in other places and have an older login API.
type Framework int

const (
	BridgeV2 Framework = iota
	// OldGo is mautrix-go's first bridge framework (Discord).
	OldGo
	// OldPython is mautrix-python (Google Chat).
	OldPython
)

// wiring returns the keys that link a bridge to Synapse, its database and
// Honeycomb, by where the framework keeps them.
func (f Framework) wiring(s settings.Settings, b settings.Bridge) map[string]any {
	w := map[string]any{
		"homeserver.domain":   s.ServerName,
		"appservice.id":       b.ASID(),
		"appservice.as_token": b.Secrets.ASToken,
		"appservice.hs_token": b.Secrets.HSToken,
		"appservice.port":     Port,
		"appservice.address":  Address(b.ID),
		"appservice.hostname": "0.0.0.0",
	}
	if f == BridgeV2 {
		w["provisioning.shared_secret"] = b.Secrets.Provisioning
	} else {
		w["bridge.provisioning.shared_secret"] = b.Secrets.Provisioning
		w["bridge.provisioning.prefix"] = "/_matrix/provision"
	}
	return w
}

// oldBase is Base for the two older frameworks.
func oldBase(f Framework, example map[string]any, s settings.Settings, b settings.Bridge, primary bool) map[string]any {
	cfg := yamlx.Clone(example).(map[string]any)
	set := func(path string, v any) { setPath(cfg, path, v) }
	setIfPresent := func(path string, v any) {
		if _, ok := getPath(cfg, path); ok {
			setPath(cfg, path, v)
		}
	}
	for path, v := range f.wiring(s, b) {
		set(path, v)
	}
	set("homeserver.address", SynapseAddress)
	set("homeserver.software", "standard")

	db := fmt.Sprintf("postgres://%s:%s@honeycomb-postgres/%s?sslmode=disable",
		DatabaseUser(b.ID), b.Secrets.DBPassword, DatabaseName(b.ID))
	botName, botAvatar, placeholder := "appservice.bot.username", "appservice.bot.avatar", "{{.}}"
	perms := map[string]any{s.ServerName: "user"}
	if f == OldPython {
		set("appservice.database", db)
		botName, botAvatar, placeholder = "appservice.bot_username", "appservice.bot_avatar", "{userid}"
	} else {
		set("appservice.database.type", "postgres")
		set("appservice.database.uri", db)
		perms["*"] = "relay"
	}
	if s.AdminUser != "" {
		perms[s.AdminUser] = "admin"
	}
	set("bridge.permissions", perms)

	if b.BotAvatar != "" {
		set(botAvatar, b.BotAvatar)
	}
	if !primary {
		set("bridge.username_template", b.ID+"_"+placeholder)
		set(botName, b.ID+"bot")
	}

	set("bridge.double_puppet_server_map", map[string]any{s.ServerName: SynapseAddress})
	set("bridge.double_puppet_allow_discovery", false)
	set("bridge.login_shared_secret_map", map[string]any{s.ServerName: "as_token:" + s.DoublePuppet.ASToken})

	// Without MSC4190 the bridge makes its encryption device by logging in,
	// which stops working once sign-in goes through MAS. Turning encryption
	// off then would strand the encrypted chats, so it never starts.
	_, msc4190 := getPath(cfg, "bridge.encryption.msc4190")
	set("bridge.encryption.allow", msc4190)
	set("bridge.encryption.default", msc4190)
	set("bridge.encryption.require", false)
	setIfPresent("bridge.encryption.msc4190", true)

	// Off by default in the Discord bridge, on in all the others.
	for path, n := range map[string]int{"initial.dm": 50, "initial.channel": 50, "missed.dm": 200, "missed.channel": 200} {
		setIfPresent("bridge.backfill.forward_limits."+path, n)
	}

	// The bridge can't write its config, so it would make a new key every start.
	if v, ok := getPath(cfg, "bridge.avatar_proxy_key"); ok && v == "generate" {
		sum := sha256.Sum256([]byte(b.Secrets.Provisioning + ":avatar_proxy_key"))
		set("bridge.avatar_proxy_key", hex.EncodeToString(sum[:]))
	}

	if f == OldPython {
		// Python's own logging format: keep it, minus the file.
		if h, ok := getPath(cfg, "logging.handlers"); ok {
			if m, ok := h.(map[string]any); ok {
				delete(m, "file")
			}
		}
		set("logging.root.handlers", []any{"console"})
		set("logging.root.level", "INFO")
		setIfPresent("logging.loggers.mau.level", "INFO")
	} else {
		set("logging", stdoutLogging())
	}
	return cfg
}

func stdoutLogging() map[string]any {
	return map[string]any{
		"min_level": "info",
		"writers":   []any{map[string]any{"type": "stdout", "format": "pretty"}},
	}
}

// UsernameTemplate returns the ghosts' username template and where it's kept.
func UsernameTemplate(cfg map[string]any) (path, tmpl string) {
	for _, path = range []string{"appservice.username_template", "bridge.username_template"} {
		if v, ok := getPath(cfg, path); ok {
			tmpl, _ = v.(string)
			return path, tmpl
		}
	}
	return "appservice.username_template", ""
}

// LoginsSQL selects who has logged in to a bridge, from its own database: a
// Matrix ID and the name of the account, if the bridge keeps one.
func LoginsSQL(t Type) string {
	switch t.Framework {
	case OldGo:
		return `SELECT mxid, '' FROM "user" WHERE coalesce(discord_token, '') <> ''`
	case OldPython:
		return `SELECT mxid, '' FROM "user" WHERE coalesce(cookies, '') <> ''`
	}
	return "SELECT user_mxid, coalesce(remote_name, '') FROM user_login"
}

// ExampleCommand writes the bridge's full example config to a file.
func (t Type) ExampleCommand(file string) []string {
	if t.Framework == BridgeV2 {
		return []string{t.Binary, "-e", "-c", file}
	}
	return []string{"cp", t.Example, file}
}

func cutTemplate(tmpl string) (string, bool) {
	for _, ph := range []string{"{{.}}", "{userid}"} {
		if prefix, _, ok := strings.Cut(tmpl, ph); ok {
			return prefix, true
		}
	}
	return "", false
}
