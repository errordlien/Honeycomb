package render

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

func testSettings() settings.Settings {
	s := *settings.Defaults()
	s.ServerName = "example.com"
	s.PublicBaseURL = "https://matrix.example.com"
	return s
}

func TestSynapseBaseDefaults(t *testing.T) {
	cfg := SynapseBase(testSettings())
	if cfg["public_baseurl"] != "https://matrix.example.com/" {
		t.Errorf("public_baseurl = %v", cfg["public_baseurl"])
	}
	if cfg["max_event_delay_duration"] != ScheduledSendLimit {
		t.Error("scheduled send should be on by default for Nectar")
	}
	if cfg["serve_server_wellknown"] != false {
		t.Error("delegated setups must not let Synapse serve m.server (it points at server_name)")
	}
	if _, ok := cfg["url_preview_ip_range_blacklist"]; !ok {
		t.Error("previews on without an IP blacklist would let Synapse fetch LAN addresses")
	}
	if _, ok := cfg["enable_registration_without_verification"]; ok {
		t.Error("closed registration shouldn't need the verification bypass")
	}
	// Round-trips through YAML cleanly.
	data, err := yamlx.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	back, err := yamlx.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if !yamlx.Equal(back, cfg) {
		t.Error("generated config changes when re-parsed")
	}
}

func TestSynapseBaseOptions(t *testing.T) {
	s := testSettings()
	s.PublicBaseURL = "https://example.com/"
	s.Synapse.Federation = false
	s.Registration.Open, s.Registration.RequireToken = true, false
	s.Synapse.ScheduledSend = false
	cfg := SynapseBase(s)
	if cfg["serve_server_wellknown"] != true {
		t.Error("without delegation Synapse can serve m.server itself")
	}
	if l, _ := cfg["federation_domain_whitelist"].([]any); l == nil || len(l) != 0 {
		t.Error("federation off should whitelist nothing")
	}
	if cfg["enable_registration_without_verification"] != true {
		t.Error("open sign-up without tokens needs the explicit flag or Synapse won't start")
	}
	if _, ok := cfg["max_event_delay_duration"]; ok {
		t.Error("scheduled send off should drop max_event_delay_duration")
	}
}

func TestSigningKeyFormat(t *testing.T) {
	k, err := NewSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^ed25519 a_[a-z0-9]{4} [A-Za-z0-9+/]{43}\n$`).MatchString(k) {
		t.Fatalf("unexpected key format %q", k)
	}
}

func TestAppserviceFilesFollowEnabledBridges(t *testing.T) {
	s := *settings.Defaults()
	s.ServerName = "example.com"
	if _, ok := SynapseBase(s)["app_service_config_files"]; ok {
		t.Fatal("app_service_config_files set without bridges")
	}
	s.Bridges = []settings.Bridge{{ID: "whatsapp", Type: "whatsapp", Enabled: true}, {ID: "signal", Type: "signal"}}
	got := SynapseBase(s)["app_service_config_files"]
	want := []any{"/data/appservices/doublepuppet.yaml", "/data/appservices/whatsapp.yaml"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("app_service_config_files = %v, want %v", got, want)
	}
}
