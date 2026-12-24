package alerts

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

const me = "@me:example.com"

type sent struct {
	user, room, problem, body string
}

type fake struct {
	t       *testing.T
	m       *Monitor
	st      *settings.Store
	path    string
	clock   time.Time
	logins  map[string][]Login // by bridge
	down    map[string]bool
	unheard map[string]bool // Honeycomb can't get through, but the bridge runs
	sendErr error
	sent    []sent
}

func (f *fake) BridgeUsers(context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	for b := range f.logins {
		out[b] = []string{me}
	}
	return out, nil
}
func (f *fake) BridgeUp(_ context.Context, id string) (bool, error) { return !f.down[id], nil }
func (f *fake) BridgeTitle(b settings.Bridge) string                { return strings.ToUpper(b.ID[:1]) + b.ID[1:] }
func (f *fake) AccountClosed(context.Context, string) bool          { return false }
func (f *fake) SendNotice(_ context.Context, user, room string, c map[string]any) (string, error) {
	if f.sendErr != nil {
		return "", f.sendErr
	}
	f.sent = append(f.sent, sent{user, room, c[ContentKey].(map[string]any)["problem"].(string), c["body"].(string)})
	return "!r:example.com", nil
}
func (f *fake) ask(_ context.Context, b settings.Bridge, _ string) ([]Login, error) {
	if f.down[b.ID] || f.unheard[b.ID] {
		return nil, errors.New("connection refused")
	}
	return f.logins[b.ID], nil
}

func (f *fake) open() {
	f.t.Helper()
	m, err := New(f.st, f, f.path, f.ask)
	if err != nil {
		f.t.Fatal(err)
	}
	m.now = func() time.Time { return f.clock }
	if err := m.findUsers(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	f.m = m
}

// run checks every minute for d and returns the problems told about, joined.
func (f *fake) run(d time.Duration) string {
	n := len(f.sent)
	for end := f.clock.Add(d); f.clock.Before(end); f.clock = f.clock.Add(time.Minute) {
		f.m.check(context.Background())
	}
	var got []string
	for _, s := range f.sent[n:] {
		got = append(got, s.problem)
	}
	return strings.Join(got, " ")
}

func (f *fake) state(bridge, state string) {
	f.logins[bridge] = []Login{{ID: "1", Name: "+61 400", State: state}}
}

func (f *fake) want(got, want string) {
	f.t.Helper()
	if got != want {
		f.t.Fatalf("told %q, want %q", got, want)
	}
}

func start(t *testing.T, ids ...string) *fake {
	t.Helper()
	dir := t.TempDir()
	st, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update(func(s *settings.Settings) error {
		s.ServerName, s.SetupComplete = "example.com", true
		for _, id := range ids {
			s.Bridges = append(s.Bridges, settings.Bridge{ID: id, Type: id, Enabled: true})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f := &fake{t: t, st: st, path: filepath.Join(dir, "alerts.json"), clock: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		logins: map[string][]Login{}, down: map[string]bool{}, unheard: map[string]bool{}}
	for _, id := range ids {
		f.state(id, "CONNECTED")
	}
	f.open()
	return f
}

func TestSignedOut(t *testing.T) {
	f := start(t, "whatsapp")
	f.want(f.run(time.Hour), "")
	f.state("whatsapp", "BAD_CREDENTIALS")
	f.want(f.run(2*time.Minute), "")
	f.want(f.run(24*time.Hour), "signed_out")
	if s := f.sent[0]; s.user != me || !strings.HasPrefix(s.body, "Whatsapp (+61 400) signed you out.") {
		t.Fatalf("%+v", s)
	}
	if p := f.m.Problems(); len(p) != 1 || p[0].Problem != SignedOut {
		t.Fatalf("problems: %+v", p)
	}

	// A restart remembers who was told, and which chat to use.
	f.open()
	f.want(f.run(time.Hour), "")
	f.state("whatsapp", "CONNECTING")
	f.want(f.run(time.Hour), "")
	f.state("whatsapp", "CONNECTED")
	f.want(f.run(time.Hour), "connected")
	if f.sent[1].room != "!r:example.com" {
		t.Errorf("used another chat: %+v", f.sent[1])
	}
	if len(f.m.Problems()) != 0 {
		t.Error("still a problem")
	}
}

func TestBriefDropsStayQuiet(t *testing.T) {
	f := start(t, "whatsapp")
	for range 5 {
		f.state("whatsapp", "TRANSIENT_DISCONNECT")
		f.want(f.run(20*time.Minute), "")
		f.state("whatsapp", "CONNECTED")
		f.want(f.run(5*time.Minute), "")
	}
	f.down["whatsapp"] = true
	f.want(f.run(9*time.Minute), "")
	delete(f.down, "whatsapp")
	f.want(f.run(time.Hour), "")

	f.state("whatsapp", "UNKNOWN_ERROR")
	f.want(f.run(time.Hour), "disconnected")
	f.state("whatsapp", "CONNECTED")
	f.want(f.run(time.Minute), "connected")
	// On and off again soon after isn't news.
	f.state("whatsapp", "UNKNOWN_ERROR")
	f.want(f.run(time.Hour), "")
	// Being signed out is.
	f.state("whatsapp", "BAD_CREDENTIALS")
	f.want(f.run(time.Hour), "signed_out")
}

func TestStopped(t *testing.T) {
	f := start(t, "whatsapp")
	f.run(time.Minute)
	f.unheard["whatsapp"] = true
	f.want(f.run(time.Hour), "")
	f.down["whatsapp"] = true
	f.want(f.run(time.Hour), "stopped")
	f.down, f.unheard = map[string]bool{}, map[string]bool{}
	f.want(f.run(time.Hour), "connected")
}

// A bridge that's already down when Honeycomb first looks is known from its
// database.
func TestStoppedFromTheStart(t *testing.T) {
	f := start(t, "whatsapp")
	f.down["whatsapp"] = true
	f.want(f.run(time.Hour), "stopped")
}

func TestServerOffline(t *testing.T) {
	f := start(t, "whatsapp", "signal")
	f.run(time.Minute)
	f.state("whatsapp", "TRANSIENT_DISCONNECT")
	f.state("signal", "TRANSIENT_DISCONNECT")
	f.want(f.run(2*time.Hour), "")
	// Back online, but WhatsApp takes a little longer.
	f.state("signal", "CONNECTED")
	f.want(f.run(20*time.Minute), "")
	f.state("whatsapp", "CONNECTED")
	f.want(f.run(time.Hour), "")

	f.state("whatsapp", "TRANSIENT_DISCONNECT")
	f.state("signal", "TRANSIENT_DISCONNECT")
	f.want(f.run(4*time.Hour), "disconnected disconnected")
}

func TestDisconnectedOnPurpose(t *testing.T) {
	f := start(t, "whatsapp", "discord")
	f.run(time.Minute)
	// The current bridges keep a login the network signed out, so one that's
	// gone was removed by its owner.
	f.logins["whatsapp"] = nil
	f.want(f.run(time.Hour), "")
	if len(f.m.users["whatsapp"]) != 0 {
		t.Error("still asking about a login that's gone")
	}
	// Discord's drops it, unless it was disconnected here.
	f.logins["discord"] = nil
	f.want(f.run(time.Hour), "signed_out")
	f.state("discord", "CONNECTED")
	f.want(f.run(time.Minute), "connected")
	f.logins["discord"] = nil
	f.m.Forget("discord", me, "1")
	f.clock = f.clock.Add(time.Minute)
	f.want(f.run(time.Hour), "")

	// Signing in again is picked up straight away.
	f.state("whatsapp", "BAD_CREDENTIALS")
	f.m.Watch("whatsapp", me)
	f.want(f.run(time.Hour), "signed_out")
}

func TestFailedMessageIsTriedAgain(t *testing.T) {
	f := start(t, "whatsapp")
	f.state("whatsapp", "BAD_CREDENTIALS")
	f.sendErr = errors.New("Synapse is down")
	f.want(f.run(time.Hour), "")
	f.sendErr = nil
	f.want(f.run(time.Hour), "signed_out")
}

func TestContent(t *testing.T) {
	a := alert{key: key{"instagram", me, "7"}, title: "Instagram", name: "me", problem: NeedsAction, message: "Check\n your " + strings.Repeat("x", 300)}
	c := a.content()
	d := c[ContentKey].(map[string]any)
	if d["bridge"] != "instagram" || d["login"] != "7" || d["problem"] != "needs_action" || len([]rune(d["reason"].(string))) != 200 {
		t.Errorf("details: %v", d)
	}
	if !strings.Contains(c["body"].(string), "What the bridge said: Check your x") {
		t.Errorf("body: %s", c["body"])
	}
}
