package bridges

import (
	"os"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

func fixture(t *testing.T) (map[string]any, settings.Settings, settings.Bridge) {
	t.Helper()
	data, err := os.ReadFile("testdata/example-config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ex, err := yamlx.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	s := *settings.Defaults()
	s.ServerName = "example.com"
	s.AdminUser = "@me:example.com"
	b := settings.Bridge{ID: "whatsapp", Type: "whatsapp", Enabled: true, Secrets: settings.NewBridgeSecrets()}
	s.Bridges = []settings.Bridge{b}
	return ex, s, b
}

func get(t *testing.T, m map[string]any, path string) any {
	t.Helper()
	v, ok := getPath(m, path)
	if !ok {
		t.Fatalf("%s missing", path)
	}
	return v
}

func TestBaseWiresBridge(t *testing.T) {
	ex, s, b := fixture(t)
	cfg := Base(ex, s, b, true)
	want := map[string]any{
		"homeserver.address":              SynapseAddress,
		"homeserver.domain":               "example.com",
		"appservice.address":              "http://honeycomb-bridge-whatsapp:29318",
		"appservice.hostname":             "0.0.0.0",
		"appservice.id":                   "whatsapp",
		"appservice.as_token":             b.Secrets.ASToken,
		"appservice.username_template":    "whatsapp_{{.}}",
		"appservice.bot.username":         "whatsappbot",
		"provisioning.shared_secret":      b.Secrets.Provisioning,
		"matrix.ghost_extra_profile_info": true,
		"bridge.phone_numbers_in_profile": true,
		"encryption.allow":                true,
		"encryption.pickle_key":           b.Secrets.PickleKey,
	}
	for path, w := range want {
		if got := get(t, cfg, path); !yamlx.Equal(got, w) {
			t.Errorf("%s = %v, want %v", path, got, w)
		}
	}
	if uri := get(t, cfg, "database.uri").(string); !strings.Contains(uri, "@honeycomb-postgres/bridge_whatsapp?") {
		t.Errorf("database.uri = %s", uri)
	}
	perms := get(t, cfg, "bridge.permissions").(map[string]any)
	if perms["@me:example.com"] != "admin" || perms["example.com"] != "user" {
		t.Errorf("permissions = %v", perms)
	}
	for _, p := range []string{"public_media.signing_key", "direct_media.server_key"} {
		if v := get(t, cfg, p); v == "generate" || v == "" {
			t.Errorf("%s not filled in: %v", p, v)
		}
	}
	if v := get(t, cfg, "double_puppet.secrets").(map[string]any)["example.com"]; v != "as_token:"+s.DoublePuppet.ASToken {
		t.Errorf("double puppet secret = %v", v)
	}
	// Rendering twice gives the same config, so containers aren't
	// recreated for nothing.
	if !yamlx.Equal(cfg, Base(ex, s, b, true)) {
		t.Error("Base isn't deterministic")
	}
	// The example itself is untouched.
	if get(t, ex, "appservice.as_token") == b.Secrets.ASToken {
		t.Error("Base modified the example")
	}
}

func TestSecondInstanceGetsOwnPrefix(t *testing.T) {
	ex, s, _ := fixture(t)
	b := settings.Bridge{ID: "whatsappwork", Type: "whatsapp", Secrets: settings.NewBridgeSecrets()}
	cfg := Base(ex, s, b, false)
	if p, _ := UsernamePrefix(cfg); p != "whatsappwork_" {
		t.Errorf("prefix = %q", p)
	}
	if BotUsername(cfg) != "whatsappworkbot" {
		t.Errorf("bot = %q", BotUsername(cfg))
	}
}

func TestRegistration(t *testing.T) {
	ex, s, b := fixture(t)
	reg, err := Registration(Base(ex, s, b, true), s, b)
	if err != nil {
		t.Fatal(err)
	}
	if reg["url"] != "http://honeycomb-bridge-whatsapp:29318" || reg["as_token"] != b.Secrets.ASToken {
		t.Errorf("registration = %v", reg)
	}
	users := reg["namespaces"].(map[string]any)["users"].([]any)
	regexes := []string{}
	for _, u := range users {
		regexes = append(regexes, u.(map[string]any)["regex"].(string))
	}
	want := []string{`^@whatsappbot:example\.com$`, `^@whatsapp_.+:example\.com$`}
	if strings.Join(regexes, " ") != strings.Join(want, " ") {
		t.Errorf("regexes = %v, want %v", regexes, want)
	}
	dp := DoublePuppetRegistration(s)
	if dp["url"] != nil || dp["as_token"] != s.DoublePuppet.ASToken {
		t.Errorf("double puppet registration = %v", dp)
	}
}

func TestGuard(t *testing.T) {
	ex, s, b := fixture(t)
	cfg := Base(ex, s, b, true)
	if errs, _ := Guard(s, b, cfg); len(errs) > 0 {
		t.Fatalf("generated config rejected: %v", errs)
	}
	bad := yamlx.Clone(cfg).(map[string]any)
	setPath(bad, "appservice.port", 1234)
	setPath(bad, "provisioning.shared_secret", "x")
	setPath(bad, "matrix.ghost_extra_profile_info", false)
	errs, warns := Guard(s, b, bad)
	if len(errs) != 2 {
		t.Errorf("errors = %v", errs)
	}
	if len(warns) != 1 {
		t.Errorf("warnings = %v", warns)
	}
}

func TestInstanceIDs(t *testing.T) {
	for _, id := range []string{"whatsapp", "meta2", "ig"} {
		if err := ValidateInstanceID(id); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
	for _, id := range []string{"x", "WhatsApp", "2meta", "my-bridge", "synapse", "doublepuppet"} {
		if ValidateInstanceID(id) == nil {
			t.Errorf("%s accepted", id)
		}
	}
	if got := SuggestInstanceID("meta", map[string]bool{"meta": true, "meta2": true}); got != "meta3" {
		t.Errorf("suggest = %s", got)
	}
}

// Every bridge in the catalogue needs what the Bridges page and the bot use.
func TestCatalogIsComplete(t *testing.T) {
	for _, b := range Catalog {
		if b.Title == "" || b.Binary == "" || b.LoginHint == "" || b.Version == "" || Avatar(b.ID) == nil {
			t.Errorf("%s is missing something: %+v", b.ID, b)
		}
		if ValidateInstanceID(b.ID) != nil {
			t.Errorf("%s can't be an instance name", b.ID)
		}
	}
}

func TestWeChatSessionStaysWhereBackupsLeaveItOut(t *testing.T) {
	ex, s, b := fixture(t)
	if _, ok := getPath(Base(ex, s, b, true), "network.agent_wechat"); ok {
		t.Error("another bridge got WeChat's settings")
	}
	ex["network"] = map[string]any{"agent_wechat": map[string]any{"data_dir": "./wechat"}}
	if got := get(t, Base(ex, s, b, true), "network.agent_wechat.data_dir"); got != "/data/wechat" {
		t.Errorf("data_dir = %v", got)
	}
	cfg := Base(ex, s, b, true)
	if errs, _ := Guard(s, b, cfg); len(errs) != 0 {
		t.Errorf("Honeycomb's own config is refused: %v", errs)
	}
	setPath(cfg, "network.agent_wechat.data_dir", "/data/session")
	if errs, _ := Guard(s, b, cfg); len(errs) != 1 {
		t.Errorf("a moved session gave %v", errs)
	}
}
