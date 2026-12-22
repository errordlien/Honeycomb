package render

import (
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

func callsSettings() settings.Settings {
	s := testSettings()
	s.Calls.Enabled = true
	s.Calls.PublicURL = "https://rtc.example.com/"
	s.Calls.Secrets = settings.NewCallsSecrets()
	return s
}

func TestCallsSynapse(t *testing.T) {
	if _, ok := SynapseBase(testSettings())["matrix_rtc"]; ok {
		t.Fatal("matrix_rtc set while calls are off")
	}
	s := callsSettings()
	cfg := SynapseBase(s)
	for _, flag := range []string{"msc4143_enabled", "msc4502_enabled", "msc4512_enabled", "msc4222_enabled"} {
		if v, _ := yamlx.Get(cfg, "experimental_features."+flag); v != true {
			t.Errorf("%s not on", flag)
		}
	}
	tr, _ := yamlx.Get(cfg, "matrix_rtc.transports")
	list, _ := tr.([]any)
	if len(list) != 2 {
		t.Fatalf("transports = %v", tr)
	}
	first := list[0].(map[string]any)
	if first["type"] != "m.livekit" || first["url"] != "wss://rtc.example.com" {
		t.Errorf("first transport = %v", first)
	}
	// LIVEKIT_URL must be byte-for-byte the transport url.
	found := false
	for _, e := range CallsAuthEnv(s) {
		if e == "LIVEKIT_URL=wss://rtc.example.com" {
			found = true
		}
	}
	if !found {
		t.Error("lk-jwt-service LIVEKIT_URL doesn't match the transport url")
	}
	if cfg["max_event_delay_duration"] != ScheduledSendLimit {
		t.Error("calls shouldn't shorten the send-later limit")
	}
	s.Synapse.ScheduledSend = false
	if SynapseBase(s)["max_event_delay_duration"] != "24h" {
		t.Error("calls need delayed events even without send-later")
	}
	files := AppserviceFiles(s)
	if len(files) != 1 || files[0] != "/data/appservices/lk-jwt-service.yaml" {
		t.Errorf("appservice files = %v", files)
	}
}

func TestCallsRegistrationAndLiveKit(t *testing.T) {
	s := callsSettings()
	reg := CallsRegistration(s)
	if reg["io.element.msc4512.proxy_prefix"] != "rtc/livekit" || reg["url"] != nil {
		t.Errorf("registration = %v", reg)
	}
	lk := LiveKitBase(s)
	if v, _ := yamlx.Get(lk, "room.auto_create"); v != false {
		t.Error("only lk-jwt-service should create LiveKit rooms")
	}
	if v, _ := yamlx.Get(lk, "rtc.use_external_ip"); v != true {
		t.Error("without a node IP LiveKit should find its public IP")
	}
	s.Calls.NodeIP = "203.0.113.5"
	if v, _ := yamlx.Get(LiveKitBase(s), "rtc.node_ip"); v != "203.0.113.5" {
		t.Error("node IP not passed to LiveKit")
	}
	if k, _ := yamlx.Get(lk, "keys"); k.(map[string]any)[LiveKitAPIKey] != s.Calls.Secrets.APISecret {
		t.Error("LiveKit key doesn't match lk-jwt-service's")
	}
}
