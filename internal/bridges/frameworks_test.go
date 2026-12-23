package bridges

import (
	"os"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

func oldFixture(t *testing.T, typeID, id string) (map[string]any, settings.Settings, settings.Bridge) {
	t.Helper()
	data, err := os.ReadFile("testdata/" + typeID + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	ex, err := yamlx.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	s := *settings.Defaults()
	s.ServerName, s.AdminUser = "example.com", "@me:example.com"
	b := settings.Bridge{ID: id, Type: typeID, Enabled: true, Secrets: settings.NewBridgeSecrets()}
	return Base(ex, s, b, id == typeID), s, b
}

func TestOldFrameworks(t *testing.T) {
	for _, c := range []struct {
		typeID, id, prefix, bot string
		want                    map[string]any
	}{
		{"discord", "discord", "discord_", "discordbot", map[string]any{
			"appservice.database.type": "postgres", "bridge.encryption.allow": true, "bridge.encryption.msc4190": true,
			"bridge.backfill.forward_limits.initial.dm": 50,
		}},
		{"discord", "guilds", "guilds_", "guildsbot", nil},
		// This version can't make its encryption device under MAS.
		{"googlechat", "googlechat", "googlechat_", "googlechatbot", map[string]any{
			"bridge.encryption.allow": false, "logging.root.handlers": []any{"console"},
		}},
		{"googlechat", "work", "work_", "workbot", nil},
	} {
		cfg, s, b := oldFixture(t, c.typeID, c.id)
		if errs, _ := Guard(s, b, cfg); len(errs) > 0 {
			t.Errorf("%s: the generated config fails its own checks: %v", c.id, errs)
		}
		for path, w := range c.want {
			if got := get(t, cfg, path); !yamlx.Equal(got, w) {
				t.Errorf("%s: %s = %v, want %v", c.id, path, got, w)
			}
		}
		for path, w := range map[string]any{
			"homeserver.address": SynapseAddress, "appservice.port": Port, "bridge.provisioning.shared_secret": b.Secrets.Provisioning,
			"bridge.login_shared_secret_map": map[string]any{"example.com": "as_token:" + s.DoublePuppet.ASToken},
		} {
			if got := get(t, cfg, path); !yamlx.Equal(got, w) {
				t.Errorf("%s: %s = %v, want %v", c.id, path, got, w)
			}
		}
		reg, err := Registration(cfg, s, b)
		if err != nil {
			t.Fatal(err)
		}
		users := reg["namespaces"].(map[string]any)["users"].([]any)
		if got := users[0].(map[string]any)["regex"].(string); !strings.HasPrefix(got, "^@"+c.bot+":") {
			t.Errorf("%s: bot %s", c.id, got)
		}
		if got := users[1].(map[string]any)["regex"].(string); !strings.HasPrefix(got, "^@"+c.prefix+".+:") {
			t.Errorf("%s: ghosts %s", c.id, got)
		}
		out, _ := yamlx.Marshal(cfg)
		if strings.Contains(string(out), "avatar_proxy_key: generate") || strings.Contains(string(out), "mautrix-googlechat.log") {
			t.Errorf("%s: left something the bridge would have to write", c.id)
		}
	}
}

func TestOldGuard(t *testing.T) {
	cfg, s, b := oldFixture(t, "googlechat", "googlechat")
	setPath(cfg, "bridge.encryption.allow", true)
	setPath(cfg, "bridge.provisioning.shared_secret", "x")
	errs, _ := Guard(s, b, cfg)
	if len(errs) != 2 {
		t.Errorf("want two errors: %v", errs)
	}
}

func TestCatalog(t *testing.T) {
	for _, ty := range Catalog {
		if ValidateInstanceID(ty.ID) != nil {
			t.Errorf("%s can't be an instance name", ty.ID)
		}
		if Avatar(ty.ID) == nil {
			t.Errorf("%s has no avatar", ty.ID)
		}
		if ty.Releases != Unreleased && ty.VersionID(ty.Image) == "" {
			t.Errorf("%s: %s isn't one of its versions", ty.ID, ty.Image)
		}
		if (ty.Framework == BridgeV2) != (ty.Example == "") {
			t.Errorf("%s: no way to get its example config", ty.ID)
		}
		for _, o := range ty.Setup {
			if _, ok := lookupOption(ty.ID, o.Path); !ok {
				t.Errorf("%s: %s can't be set", ty.ID, o.Path)
			}
		}
	}
}

func TestVersionID(t *testing.T) {
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, c := range []struct{ typeID, tag, want string }{
		{"meta", ":v26.12", "v26.12"},
		{"meta", ":v26.12.1", "v26.12.1"},
		{"meta", ":ig-v26.12", ""},
		{"meta", ":v0.2612.0", ""},
		{"meta", ":latest", ""},
		{"meta", ":0123456789abcdef0123456789abcdef01234567-amd64", ""},
		{"instagram", ":ig-v26.12", "v26.12"},
		{"instagram", ":v26.12", ""},
		{"discord", ":v0.7.7", "v0.7.7"},
		{"discord", ":v26.12", ""}, // a rewrite, which Honeycomb can't run yet
		{"discord", ":v0.2701.0", ""},
		{"irc", ":latest", ""},
		{"irc", "@" + digest, digest},
		{"signal", "x:v26.12", ""},
	} {
		ty, _ := Lookup(c.typeID)
		if got := ty.VersionID(ty.Repo() + c.tag); got != c.want {
			t.Errorf("%s%s: %q, want %q", c.typeID, c.tag, got, c.want)
		}
	}
	ty, _ := Lookup("signal")
	for _, bad := range []string{"latest", "v26.12@sha256:x", "../x", "v26.12\n"} {
		if image, ok := ty.ImageFor(bad); ok {
			t.Errorf("%q became %s", bad, image)
		}
	}
}

func TestCheckSetup(t *testing.T) {
	ty, _ := Lookup("telegram")
	if CheckSetup(ty, map[string]any{"network.api_id": 1.0}) == nil {
		t.Error("a missing API hash is fine")
	}
	if err := CheckSetup(ty, map[string]any{"network.api_id": 1.0, "network.api_hash": "x"}); err != nil {
		t.Error(err)
	}
}
