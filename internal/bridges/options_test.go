package bridges

import "testing"

func TestOptionsFollowConfig(t *testing.T) {
	ex, s, b := fixture(t)
	cfg := Base(ex, s, b, true)
	opts, values := OptionValues("whatsapp", cfg)
	have := map[string]bool{}
	for _, o := range opts {
		have[o.Path] = true
	}
	// Common options exist in the bridgev2 example; WhatsApp's network.*
	// ones don't in this fixture (it has no network section), so they're
	// left out rather than shown with no value.
	for _, p := range []string{"backfill.enabled", "backfill.max_initial_messages", "encryption.default", "bridge.personal_filtering_spaces"} {
		if !have[p] {
			t.Errorf("%s missing", p)
		}
	}
	if have["network.history_sync.request_full_sync"] {
		t.Error("option shown that the config doesn't have")
	}
	if values["backfill.enabled"] != true {
		t.Errorf("backfill.enabled = %v (preset turns it on)", values["backfill.enabled"])
	}
}

func TestSetOptions(t *testing.T) {
	ex, s, b := fixture(t)
	cfg := Base(ex, s, b, true)
	changed, err := SetOptions("whatsapp", cfg, map[string]any{"backfill.max_initial_messages": float64(200), "encryption.default": false})
	if err != nil || len(changed) != 2 {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if v, _ := getPath(cfg, "backfill.max_initial_messages"); v != 200 {
		t.Errorf("max_initial_messages = %v", v)
	}
	bad := []map[string]any{
		{"appservice.as_token": "x"},                     // not a form option
		{"backfill.enabled": "yes"},                      // wrong kind
		{"backfill.max_initial_messages": float64(-5)},   // below minimum
		{"backfill.max_initial_messages": 2.5},           // not whole
		{"network.history_sync.request_full_sync": true}, // not in this config
	}
	for _, v := range bad {
		if _, err := SetOptions("whatsapp", Base(ex, s, b, true), v); err == nil {
			t.Errorf("%v accepted", v)
		}
	}
}

func TestBotAvatarUsed(t *testing.T) {
	ex, s, b := fixture(t)
	if Avatar("whatsapp") == nil || Avatar("nope") != nil {
		t.Fatal("embedded avatars wrong")
	}
	b.BotAvatar = "mxc://example.com/abc"
	if v, _ := getPath(Base(ex, s, b, true), "appservice.bot.avatar"); v != "mxc://example.com/abc" {
		t.Errorf("bot avatar = %v", v)
	}
}
