package stack

import (
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func TestMediaPorts(t *testing.T) {
	m := New(inspectOnly{}, nil, Paths{})
	open := func(mediaProxy bool, p settings.Proxy) bool {
		s := settings.Settings{Calls: settings.DefaultCalls(), Proxy: p}
		s.Calls.MediaProxy = mediaProxy
		spec := m.liveKitSpec(s, "")
		if (spec.Ports[7881] == 7881) != (spec.UDPPorts[7882] == 7882) {
			t.Errorf("one media port without the other: %v %v", spec.Ports, spec.UDPPorts)
		}
		return spec.UDPPorts[7882] == 7882
	}
	if !open(false, settings.Proxy{}) || !open(true, settings.Proxy{Upstream: "192.168.1.10"}) {
		t.Error("media can't reach LiveKit")
	}
	// Caddy needs the ports for itself, also on an install that kept its others.
	if open(true, settings.Proxy{}) || open(true, settings.Proxy{KeepPorts: true}) {
		t.Error("LiveKit holds the ports Caddy needs")
	}
}
