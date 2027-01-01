package watch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/alerts"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/jobs"
	"github.com/errordlien/honeycomb/internal/settings"
)

const admin = "@me:example.com"

// fake is a server with a Synapse, a PostgreSQL and bridges, and a clock.
type fake struct {
	t       *testing.T
	w       *Watch
	st      *settings.Store
	path    string
	clock   time.Time
	boxes   map[string]*docker.ContainerInfo
	err     error // Docker's
	revives int
	// revived says what a restart does. Nil makes the bridge healthy.
	revived func(id string) error
	other   bool // somebody else's job runs
	told    []string
	problem []string
	tellErr error
}

func (f *fake) BridgeTitle(b settings.Bridge) string { return strings.ToUpper(b.ID[:1]) + b.ID[1:] }
func (f *fake) Container(_ context.Context, svc string) (*docker.ContainerInfo, error) {
	if f.err != nil {
		return nil, f.err
	}
	if b := f.boxes[svc]; b != nil {
		c := *b
		return &c, nil
	}
	return nil, docker.ErrNotFound
}
func (f *fake) Counters(context.Context, string) (docker.Counters, error) {
	s := uint64(f.clock.Unix())
	return docker.Counters{CPU: s * 5e8, System: s * 4e9, Cores: 4, MemBytes: 100, MemLimit: 1000, NetIn: s * 10, NetOut: s * 20, DiskRead: s * 30}, nil
}
func (f *fake) ReviveBridge(_ context.Context, id string, _ func(string, ...any)) (bool, error) {
	f.revives++
	if f.revived != nil {
		return true, f.revived(id)
	}
	f.set("bridge-"+id, "running", "healthy")
	return true, nil
}
func (f *fake) Active() (*jobs.Job, bool) {
	if f.other {
		return &jobs.Job{ID: "other"}, true
	}
	return nil, false
}
func (f *fake) Start(_ string, fn func(context.Context, func(string, ...any)) error) (*jobs.Job, error) {
	if f.other {
		return nil, jobs.ErrBusy{}
	}
	_ = fn(context.Background(), func(string, ...any) {})
	return &jobs.Job{ID: "mine"}, nil
}

func (f *fake) set(svc, status, health string) {
	b := f.boxes[svc]
	if b == nil {
		b = &docker.ContainerInfo{ID: svc + "-1"}
		f.boxes[svc] = b
	}
	b.State.Status, b.State.Running, b.State.Restarting = status, status == "running" || status == "restarting", status == "restarting"
	b.State.Health = &struct{ Status string }{health}
}

func (f *fake) openWatch() {
	f.t.Helper()
	w, err := New(f.st, f, f, f.path, func(_ context.Context, user string, c map[string]any) error {
		if f.tellErr != nil {
			return f.tellErr
		}
		if user != admin {
			f.t.Errorf("told %s", user)
		}
		f.told = append(f.told, c["body"].(string))
		p := ""
		if d, ok := c[alerts.ContentKey].(map[string]any); ok {
			p = d["problem"].(string)
		}
		f.problem = append(f.problem, p)
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	w.now = func() time.Time { return f.clock }
	f.w = w
}

// run looks every 30 seconds for d, and returns how many restarts that took
// and the kinds of events, joined.
func (f *fake) run(d time.Duration) (restarts int, events string) {
	before, from := f.revives, f.clock
	for end := f.clock.Add(d); f.clock.Before(end); f.clock = f.clock.Add(30 * time.Second) {
		f.w.check(context.Background())
		f.w.deliver(context.Background())
	}
	var kinds []string
	for _, e := range f.w.events {
		if !e.Time.Before(from) {
			kinds = append(kinds, e.Kind)
		}
	}
	return f.revives - before, strings.Join(kinds, " ")
}

func (f *fake) want(d time.Duration, restarts int, events string) {
	f.t.Helper()
	if n, ev := f.run(d); n != restarts || ev != events {
		f.t.Fatalf("%d restarts and events %q, want %d and %q", n, ev, restarts, events)
	}
}

func (f *fake) status(id string) Service {
	for _, s := range f.w.View(0).Services {
		if s.Bridge == id {
			return s
		}
	}
	f.t.Fatalf("no %s", id)
	return Service{}
}

func start(t *testing.T, ids ...string) *fake {
	t.Helper()
	dir := t.TempDir()
	st, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{t: t, st: st, path: filepath.Join(dir, "recovery.json"), clock: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), boxes: map[string]*docker.ContainerInfo{}}
	f.change(func(s *settings.Settings) {
		s.ServerName, s.SetupComplete, s.AdminUser = "example.com", true, admin
		for _, id := range ids {
			s.Bridges = append(s.Bridges, settings.Bridge{ID: id, Type: id, Enabled: true})
			f.set("bridge-"+id, "running", "healthy")
		}
	})
	f.set("synapse", "running", "healthy")
	f.set("postgres", "running", "healthy")
	f.openWatch()
	f.want(time.Hour, 0, "")
	return f
}

func (f *fake) change(fn func(*settings.Settings)) {
	f.t.Helper()
	if _, err := f.st.Update(func(s *settings.Settings) error { fn(s); return nil }); err != nil {
		f.t.Fatal(err)
	}
}

func TestRestartsAnUnhealthyBridge(t *testing.T) {
	f := start(t, "whatsapp", "signal")
	f.set("bridge-whatsapp", "running", "unhealthy")
	f.want(2*time.Minute, 0, "")
	if s := f.status("whatsapp"); s.Status != "down" || s.RestartAt.IsZero() {
		t.Errorf("%+v", s)
	}
	f.want(time.Hour, 1, "restarted")
	if len(f.told) != 1 || !strings.Contains(f.told[0], "running again. It stopped answering.") || f.problem[0] != "" {
		t.Errorf("told %q %q", f.told, f.problem)
	}
	if s := f.status("whatsapp"); s.Status != "ok" || s.Restarts != 1 {
		t.Errorf("%+v", s)
	}
}

func TestBriefTroubleIsLeftAlone(t *testing.T) {
	f := start(t, "whatsapp")
	for range 10 {
		f.set("bridge-whatsapp", "running", "unhealthy")
		f.want(90*time.Second, 0, "")
		f.set("bridge-whatsapp", "running", "healthy")
		f.want(time.Minute, 0, "")
	}
}

// One failed restart is enough: after that it's up to a person.
func TestFailedRestartIsntRepeated(t *testing.T) {
	f := start(t, "whatsapp")
	f.set("bridge-whatsapp", "restarting", "unhealthy")
	f.revived = func(string) error { return errors.New("no luck") }
	f.want(48*time.Hour, 1, "failed")
	if len(f.told) != 1 || f.problem[0] != "stopped" || !strings.Contains(f.told[0], "keeps crashing, and restarting it didn't help") {
		t.Errorf("told %q %q", f.told, f.problem)
	}
	if s := f.status("whatsapp"); s.Status != "failed" || s.Detail == "" {
		t.Errorf("%+v", s)
	}
	// Nor after Honeycomb itself restarts.
	f.openWatch()
	f.want(24*time.Hour, 0, "")

	// A rebuild that doesn't help changes nothing.
	f.boxes["bridge-whatsapp"].ID = "second"
	f.w.Rebuilt("whatsapp", errors.New("no"))
	f.want(24*time.Hour, 0, "failed")
	if len(f.told) != 1 {
		t.Errorf("told again: %q", f.told)
	}

	// One that does starts afresh.
	f.boxes["bridge-whatsapp"].ID = "third"
	f.set("bridge-whatsapp", "running", "healthy")
	f.w.Rebuilt("whatsapp", nil)
	f.want(time.Hour, 0, "rebuilt")
	f.revived = nil
	f.set("bridge-whatsapp", "running", "unhealthy")
	f.want(time.Hour, 1, "restarted")
}

// A bridge that breaks again after every restart can't go on for ever.
func TestRestartsAreLimited(t *testing.T) {
	f := start(t, "whatsapp")
	total := 0
	for range 20 {
		f.set("bridge-whatsapp", "running", "unhealthy")
		n, _ := f.run(5 * time.Minute)
		total += n
	}
	if total != maxRestarts {
		t.Fatalf("%d restarts in under two hours", total)
	}
	if got := strings.Join(f.problem, ","); got != ",,,stopped" {
		t.Errorf("told %q", got)
	}
	// Somebody restarts it, and it works for good.
	f.set("bridge-whatsapp", "running", "healthy")
	f.w.Restarted("whatsapp")
	f.want(time.Hour, 0, "")
}

func TestRecoversByItself(t *testing.T) {
	f := start(t, "whatsapp")
	f.revived = func(string) error { return errors.New("no luck") }
	f.set("bridge-whatsapp", "running", "unhealthy")
	f.want(time.Hour, 1, "failed")
	f.set("bridge-whatsapp", "running", "healthy")
	f.want(5*time.Minute, 0, "")
	f.want(time.Hour, 0, "recovered")
	if f.problem[len(f.problem)-1] != "connected" {
		t.Errorf("told %q", f.problem)
	}
}

// Restarting a bridge can't help while something it needs is down, or while
// Docker can't be asked.
func TestWaitsForWhatItNeeds(t *testing.T) {
	for _, svc := range []string{"synapse", "postgres"} {
		f := start(t, "whatsapp", "signal")
		f.set(svc, "running", "unhealthy")
		f.set("bridge-whatsapp", "running", "unhealthy")
		f.want(5*time.Hour, 0, "")
		if s := f.status("whatsapp"); s.Status != "waiting" {
			t.Errorf("%+v", s)
		}
		f.set(svc, "running", "healthy")
		f.want(90*time.Second, 0, "")
		f.want(time.Hour, 1, "restarted")
	}
	f := start(t, "whatsapp")
	f.set("bridge-whatsapp", "running", "unhealthy")
	f.err = errors.New("connection refused")
	f.want(time.Hour, 0, "")
	if s := f.status("whatsapp"); s.Status != "unknown" {
		t.Errorf("%+v", s)
	}
	f.err = nil
	f.want(2*time.Minute, 0, "")
}

func TestOtherJobsComeFirst(t *testing.T) {
	f := start(t, "whatsapp")
	f.other = true
	f.set("bridge-whatsapp", "exited", "unhealthy")
	f.want(time.Hour, 0, "")
	f.other = false
	f.want(9*time.Minute, 0, "")
	f.want(time.Hour, 1, "restarted")
}

func TestMissingContainerIsntMadeAgain(t *testing.T) {
	f := start(t, "whatsapp")
	delete(f.boxes, "bridge-whatsapp")
	f.want(24*time.Hour, 0, "failed")
}

func TestTurnedOff(t *testing.T) {
	f := start(t, "whatsapp")
	if err := f.w.SetAuto(false); err != nil {
		t.Fatal(err)
	}
	f.set("bridge-whatsapp", "running", "unhealthy")
	f.want(time.Hour, 0, "failed")
	if !strings.Contains(f.told[0], "automatic restarts are turned off") {
		t.Errorf("told %q", f.told)
	}
	if err := f.w.SetAuto(true); err != nil {
		t.Fatal(err)
	}
	f.want(time.Hour, 1, "restarted")

	// A bridge that's off isn't watched, nor does anyone hear with alerts off.
	f.change(func(s *settings.Settings) { s.Bridges[0].Enabled = false })
	f.set("bridge-whatsapp", "exited", "")
	f.want(time.Hour, 0, "")
	if s := f.status("whatsapp"); s.Status != "off" {
		t.Errorf("%+v", s)
	}
	f.change(func(s *settings.Settings) { s.Bridges[0].Enabled, s.Alerts.Off = true, true })
	n := len(f.told)
	f.want(time.Hour, 1, "restarted")
	if len(f.told) != n {
		t.Errorf("told %q", f.told[n:])
	}
}

func TestCrashes(t *testing.T) {
	f := start(t, "whatsapp")
	for range 5 {
		f.boxes["bridge-whatsapp"].RestartCount++
		f.run(10 * time.Minute)
	}
	if len(f.told) != 1 || !strings.Contains(f.told[0], "crashed and started again by itself") {
		t.Errorf("told %q", f.told)
	}
	if s := f.status("whatsapp"); s.Crashes != 5 || s.Restarts != 0 {
		t.Errorf("%+v", s)
	}
}

// Nothing gets lost while Synapse can't take messages, or is told twice.
func TestTellsLater(t *testing.T) {
	f := start(t, "whatsapp")
	f.tellErr = errors.New("no Synapse")
	f.set("bridge-whatsapp", "running", "unhealthy")
	f.want(time.Hour, 1, "restarted")
	f.openWatch()
	f.tellErr = nil
	f.want(time.Hour, 0, "")
	if len(f.told) != 1 {
		t.Errorf("told %q", f.told)
	}
}

func TestGraphs(t *testing.T) {
	f := start(t, "whatsapp")
	v := f.status("whatsapp")
	if n := len(v.Points); n < 59 || n > 61 {
		t.Fatalf("%d points for half an hour", n)
	}
	// 0.5 s of CPU each second, out of 4 cores' worth.
	if p := v.Points[3]; p[1] != 50 || p[2] != 100 || p[3] != 10 || p[4] != 20 || p[5] != 30 || p[6] != 0 {
		t.Errorf("%v", p)
	}
	last := v.Points[len(v.Points)-1][0]
	for _, s := range f.w.View(last).Services {
		if len(s.Points) != 0 {
			t.Errorf("%s repeats %d points", s.Name, len(s.Points))
		}
	}
	// A restart starts the counters again, which mustn't look like a spike.
	if _, ok := rates(docker.Counters{CPU: 10, System: 10}, docker.Counters{CPU: 5, System: 20}, time.Second); ok {
		t.Error("compared across a restart")
	}
}
