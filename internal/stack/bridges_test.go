package stack

import (
	"context"
	"errors"
	"testing"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/settings"
)

// inspectOnly is a Docker with containers to look at and nothing else.
type inspectOnly struct {
	Docker
	images map[string]string // container name → image
	err    error
}

func (d inspectOnly) Inspect(_ context.Context, name string) (*docker.ContainerInfo, error) {
	if d.err != nil {
		return nil, d.err
	}
	image, ok := d.images[name]
	if !ok {
		return nil, docker.ErrNotFound
	}
	info := &docker.ContainerInfo{}
	info.Config.Image = image
	return info, nil
}

func TestPinBridgeImages(t *testing.T) {
	st, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update(func(s *settings.Settings) error {
		s.Bridges = []settings.Bridge{
			{ID: "whatsapp", Type: "whatsapp", Enabled: true},
			{ID: "signal", Type: "signal"},
			{ID: "instagram", Type: "instagram", Enabled: true, Image: "me/instagram:1"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const old = "dock.mau.dev/mautrix/whatsapp:v26.01"
	d := inspectOnly{images: map[string]string{"honeycomb-bridge-whatsapp": old, "honeycomb-bridge-instagram": "me/instagram:1"}}

	// Docker not answering says nothing about what runs, so nothing is pinned.
	broken := New(inspectOnly{err: errors.New("no Docker")}, st, Paths{})
	if _, err := broken.pinBridgeImages(context.Background(), st.Get()); err == nil || st.Get().Bridges[0].Image != "" {
		t.Fatalf("pinned without Docker: %v %+v", err, st.Get().Bridges)
	}

	m := New(d, st, Paths{})
	s, err := m.pinBridgeImages(context.Background(), st.Get())
	if err != nil {
		t.Fatal(err)
	}
	signal, _ := bridges.Lookup("signal")
	for i, want := range []string{old, signal.Image, "me/instagram:1"} {
		if s.Bridges[i].Image != want || st.Get().Bridges[i].Image != want {
			t.Errorf("%s: %s, want %s", s.Bridges[i].ID, s.Bridges[i].Image, want)
		}
	}
	for _, u := range m.Updates() {
		if u.Service == "bridge-whatsapp" && u.State != "available" {
			t.Errorf("the old WhatsApp bridge isn't offered an update: %+v", u)
		}
	}
}
