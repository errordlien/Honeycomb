package stack

import (
	"testing"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
)

func TestImageState(t *testing.T) {
	for _, c := range []struct{ cur, latest, want string }{
		{"matrixdotorg/synapse:v1.167.1", "matrixdotorg/synapse:v1.167.1", "current"},
		{"matrixdotorg/synapse:v1.160.0", "matrixdotorg/synapse:v1.167.1", "available"},
		{"matrixdotorg/synapse:v1.170.0", "matrixdotorg/synapse:v1.167.1", "custom"},
		{"matrixdotorg/synapse:latest", "matrixdotorg/synapse:v1.167.1", "custom"},
		{"me/synapse:v1.1.0", "matrixdotorg/synapse:v1.167.1", "custom"},
		{"dock.mau.dev/mautrix/meta:ig-v26.11", "dock.mau.dev/mautrix/meta:ig-v26.12", "available"},
		{"dock.mau.dev/mautrix/meta:v26.11", "dock.mau.dev/mautrix/meta:ig-v26.12", "custom"},
		{"registry:5000/lk-jwt-service:0.10.2", "registry:5000/lk-jwt-service:0.11.0", "available"},
		{"searxng/searxng:2026.12.20-aaaaaaaaa", "searxng/searxng:2026.12.26-b034a411c", "available"},
		{"searxng/searxng:2026.12.26-b034a411c", "searxng/searxng:2026.12.26-b034a411c", "current"},
		{"registry:5000/lk-jwt-service", "registry:5000/lk-jwt-service:0.11.0", "custom"},
	} {
		if got := imageState(c.cur, c.latest); got != c.want {
			t.Errorf("%s vs %s: %s, want %s", c.cur, c.latest, got, c.want)
		}
	}
	if CompareVersions("v1.2.10", "v1.2.9") != 1 || CompareVersions("1.2", "v1.2.0") != 0 || CompareVersions("dev", "v1.0.0") != 0 ||
		CompareVersions("v0.0.1+abc1234", "v0.0.1") != 0 || CompareVersions("v0.0.1+abc1234", "v0.0.2") != -1 {
		t.Error("CompareVersions")
	}
}

func TestUpdatesList(t *testing.T) {
	s := *settings.Defaults()
	s.Synapse.Image = "matrixdotorg/synapse:v1.150.0"
	s.Bridges = []settings.Bridge{{ID: "whatsapp", Type: "whatsapp", Enabled: true, Image: "dock.mau.dev/mautrix/whatsapp:v26.01"}}
	got := map[string]ImageUpdate{}
	for _, u := range updates(s, func(t bridges.Type) string { return t.Image }) {
		got[u.Service] = u
	}
	if got["synapse"].State != "available" || got["sygnal"].State != "current" || got["sygnal"].Enabled {
		t.Errorf("%+v", got)
	}
	if got["bridge-whatsapp"].State != "available" {
		t.Errorf("bridge: %+v", got["bridge-whatsapp"])
	}
}
