// Package watch keeps an eye on the bridges' containers: what they use right
// now, and whether they work. One that stops working is restarted, a few times
// at most. After that it's left for a person, who can rebuild it.
package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/jobs"
	"github.com/errordlien/honeycomb/internal/settings"
)

// Server is what this needs from the rest of Honeycomb.
type Server interface {
	BridgeTitle(b settings.Bridge) string
	// Container describes a service's container, or returns
	// docker.ErrNotFound.
	Container(ctx context.Context, svc string) (*docker.ContainerInfo, error)
	Counters(ctx context.Context, svc string) (docker.Counters, error)
	// ReviveBridge restarts a bridge and waits until it's healthy. It does
	// nothing, and returns false, when the bridge is healthy by now.
	ReviveBridge(ctx context.Context, id string, log func(string, ...any)) (bool, error)
}

// Jobs runs one thing at a time, for people to follow.
type Jobs interface {
	Active() (*jobs.Job, bool)
	Start(title string, fn func(ctx context.Context, log func(string, ...any)) error) (*jobs.Job, error)
}

const (
	// liveEvery is how often to look while someone has the page open, and
	// idleEvery otherwise.
	liveEvery = 5 * time.Second
	idleEvery = 30 * time.Second
	// liveFor is how long a page counts as open after it last asked.
	liveFor = 20 * time.Second
	// history is how far back the graphs go.
	history = 30 * time.Minute
	// gap between looks after which nothing is known about the time between,
	// such as when the whole machine slept.
	gap = 2 * time.Minute

	// patience is how long a bridge may be out of order before it's
	// restarted. Docker needs about 35 seconds to call one unhealthy.
	patience = 2 * time.Minute
	// stoppedPatience is for one that was stopped, not broken. Docker starts
	// crashed ones again by itself, so somebody did that, and a backup tool
	// will start it again.
	stoppedPatience = 10 * time.Minute
	// No more than maxRestarts in restartWindow, however well they go.
	maxRestarts   = 3
	restartWindow = 6 * time.Hour
	// steadyFor is how long a bridge must work before its failure is over.
	steadyFor = 10 * time.Minute
	// crashQuiet is how long not to mention more crashes that fixed
	// themselves.
	crashQuiet = 6 * time.Hour
	// tellAgain is how long to wait after a message didn't get through.
	tellAgain = 5 * time.Minute
	// undelivered messages are old news after this.
	staleAfter = 12 * time.Hour

	keepEvents = 50
	day        = 24 * time.Hour
)

// core are the services that every bridge needs. While one is down,
// restarting bridges can't help.
var core = []struct{ name, title string }{
	{"synapse", "Synapse homeserver"},
	{"postgres", "PostgreSQL database"},
}

// condition is how a container is doing.
type condition string

const (
	healthy   condition = "healthy"
	starting  condition = "starting"
	unhealthy condition = "unhealthy"
	crashing  condition = "crashing" // it ends by itself, and Docker starts it again
	stopped   condition = "stopped"
	missing   condition = "missing"
	unknown   condition = "unknown" // Docker doesn't say
)

func conditionOf(info *docker.ContainerInfo, err error) condition {
	switch {
	case errors.Is(err, docker.ErrNotFound):
		return missing
	case err != nil:
		return unknown
	case info.State.Restarting:
		return crashing
	case info.State.Status != "running":
		return stopped
	}
	switch info.HealthStatus() {
	case "healthy", "":
		return healthy
	case "starting":
		return starting
	}
	return unhealthy
}

// Point is one moment of a service: the time in milliseconds, CPU as a
// percentage of one core, bytes of memory, then bytes a second received, sent,
// read and written.
type Point [7]float64

// series is what a service used lately. It isn't saved.
type series struct {
	points  []Point
	last    docker.Counters
	lastAt  time.Time
	started string
}

// entry follows one bridge. The exported fields are saved.
type entry struct {
	// Container is the ID of its container. A new one is a fresh start.
	Container string `json:"container,omitempty"`
	// Restarts are when it was restarted from here, lately.
	Restarts []time.Time `json:"restarts,omitempty"`
	// Crashes are when it was seen to have ended by itself, lately.
	Crashes []time.Time `json:"crashes,omitempty"`
	// Failed means it's left for a person, and Why says what was tried.
	Failed bool   `json:"failed,omitempty"`
	Why    string `json:"why,omitempty"`
	// Untried means it failed without a restart, because those were off.
	Untried   bool      `json:"untried,omitempty"`
	CrashTold time.Time `json:"crashTold,omitzero"`

	// adopt takes the next container ID without a fresh start.
	adopt    bool
	now      condition
	since    time.Time // when it stopped working; zero while it works
	good     time.Time // since when it works; zero while it doesn't
	crashed  bool      // it crashed since it last worked
	oom      bool      // for lack of memory
	waiting  string    // the service it's held up by
	reviving bool
	count    int // Docker's restart count; -1 before it's known
}

// Event is one line of the page's log.
type Event struct {
	Time   time.Time `json:"time"`
	Bridge string    `json:"bridge"`
	Title  string    `json:"title"`
	// Kind is restarted, crashed, failed, recovered or rebuilt.
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// notice is an event that the admin hasn't been told about yet.
type notice struct {
	Event
	Reason string `json:"reason,omitempty"`
}

type file struct {
	Bridges map[string]*entry `json:"bridges"`
	Events  []Event           `json:"events"`
	Outbox  []notice          `json:"outbox,omitempty"`
}

// Watch looks at the containers and acts on what it sees.
type Watch struct {
	settings *settings.Store
	server   Server
	jobs     Jobs
	// tell sends a Matrix user a message from Honeycomb.
	tell func(ctx context.Context, user string, content map[string]any) error
	path string
	now  func() time.Time

	wake    chan struct{}
	telling sync.Mutex

	mu      sync.Mutex
	entries map[string]*entry // by bridge ID
	events  []Event           // oldest first
	outbox  []notice
	series  map[string]*series // by service
	infos   map[string]look    // by service, as last seen
	looked  time.Time
	open    time.Time // when a page last asked
	untold  time.Time // when telling the admin last failed
	job     string    // the last job started here
	saved   []byte
}

type look struct {
	cond    condition
	err     error
	id      string
	started string
	count   int
	oom     bool
	stats   docker.Counters
	counted bool
	at      time.Time
}

// New makes a watch that remembers what it did in the file at path.
func New(st *settings.Store, server Server, j Jobs, path string, tell func(context.Context, string, map[string]any) error) (*Watch, error) {
	w := &Watch{
		settings: st, server: server, jobs: j, path: path, tell: tell, now: time.Now, wake: make(chan struct{}, 1),
		entries: map[string]*entry{}, series: map[string]*series{}, infos: map[string]look{},
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return w, nil
	} else if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("Bridge monitor: reading %s: %v", filepath.Base(path), err)
		return w, nil
	}
	for id, e := range f.Bridges {
		if e != nil {
			e.count = -1
			w.entries[id] = e
		}
	}
	w.events, w.outbox = f.Events, f.Outbox
	return w, nil
}

// save needs w.mu.
func (w *Watch) save() {
	data, err := json.MarshalIndent(file{Bridges: w.entries, Events: w.events, Outbox: w.outbox}, "", "  ")
	// Most looks change nothing, and writing would wake sleeping disks.
	if err == nil && !bytes.Equal(data, w.saved) {
		if err = settings.WriteFileAtomic(w.path, data, 0o600); err == nil {
			w.saved = data
		}
	}
	if err != nil {
		log.Printf("Bridge monitor: saving: %v", err)
	}
}

// Run looks until ctx ends.
func (w *Watch) Run(ctx context.Context) {
	t := time.NewTicker(liveEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-w.wake:
		}
		if !w.settings.Get().SetupComplete || !w.due() {
			continue
		}
		w.check(ctx)
		// Synapse can take its time, and the graphs shouldn't wait for it.
		go w.deliver(ctx)
	}
}

func (w *Watch) due() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	every := idleEvery
	if now.Sub(w.open) < liveFor {
		every = liveEvery
	}
	// A little early is fine; a whole tick late isn't.
	return now.Sub(w.looked) >= every-time.Second
}

// check looks at everything once, and restarts a bridge if one needs it.
func (w *Watch) check(ctx context.Context) {
	s := w.settings.Get()
	seen := w.look(ctx, s)
	if ctx.Err() != nil {
		return
	}
	active, busy := w.jobs.Active()
	for _, b := range w.judge(s, seen, busy, active) {
		if !w.revive(b) {
			break // something else is running; the next look tries again
		}
	}
}

// look asks Docker about every service at once.
func (w *Watch) look(ctx context.Context, s settings.Settings) map[string]look {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var names []string
	for _, c := range core {
		names = append(names, c.name)
	}
	for _, b := range s.EnabledBridges() {
		names = append(names, service(b.ID))
	}
	found := make([]look, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			info, err := w.server.Container(ctx, name)
			l := look{cond: conditionOf(info, err), err: err, at: w.now()}
			if err == nil {
				l.id, l.started, l.count, l.oom = info.ID, info.State.StartedAt, info.RestartCount, info.State.OOMKilled
				if info.State.Running && !info.State.Restarting {
					l.stats, err = w.server.Counters(ctx, name)
					l.counted, l.at = err == nil, w.now()
				}
			}
			found[i] = l
		})
	}
	wg.Wait()
	out := map[string]look{}
	for i, name := range names {
		out[name] = found[i]
	}
	return out
}

func service(bridge string) string { return "bridge-" + bridge }

// judge takes in what was seen, and returns the bridges to restart.
func (w *Watch) judge(s settings.Settings, seen map[string]look, busy bool, active *jobs.Job) []settings.Bridge {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	slept := !w.looked.IsZero() && now.Sub(w.looked) > gap
	w.looked, w.infos = now, seen
	w.record(seen, now)

	for id := range w.entries {
		if b, ok := s.Bridge(id); !ok || !b.Enabled {
			delete(w.entries, id)
		}
	}
	// Updates, backups and settings stop bridges on purpose.
	othersJob := busy && active.ID != w.job
	blocker := ""
	for _, c := range core {
		if seen[c.name].cond != healthy {
			blocker = c.title
			break
		}
	}

	var out []settings.Bridge
	for _, b := range s.EnabledBridges() {
		l := seen[service(b.ID)]
		e := w.entry(b.ID)
		title := w.server.BridgeTitle(b)
		e.now = l.cond
		if l.cond == unknown {
			e.since = time.Time{}
			continue
		}
		if l.cond != missing {
			if l.id != e.Container {
				if e.Container != "" && !e.adopt {
					// Rebuilt, updated or set up differently.
					*e = entry{Crashes: e.Crashes, CrashTold: e.CrashTold, now: e.now, count: -1, reviving: e.reviving}
				}
				e.Container, e.adopt, e.count = l.id, false, -1
			}
			if e.count >= 0 && l.count > e.count {
				for range min(l.count-e.count, 100) {
					e.Crashes = append(e.Crashes, now)
				}
				e.crashed = true
			}
			e.oom = l.oom || e.oom && e.crashed
			e.count = l.count
		}
		e.Crashes = within(e.Crashes, now, day)
		e.Restarts = within(e.Restarts, now, day)
		e.waiting = ""

		if l.cond == healthy {
			e.since = time.Time{}
			if e.good.IsZero() || slept {
				e.good = now
			}
			switch {
			case e.Failed && now.Sub(e.good) >= steadyFor:
				e.Failed, e.Why, e.Untried = false, "", false
				w.add(b.ID, title, "recovered", "", true)
			case e.crashed && !e.Failed && !e.reviving && !othersJob:
				// It fixed itself, but that's worth knowing once.
				tell := now.Sub(e.CrashTold) >= crashQuiet
				if tell {
					e.CrashTold = now
				}
				w.add(b.ID, title, "crashed", memory(e.oom), tell)
			}
			e.crashed, e.oom = false, false
			continue
		}

		e.good = time.Time{}
		if e.since.IsZero() || slept || othersJob {
			e.since = now
		}
		if e.Failed || e.reviving {
			continue
		}
		if blocker != "" {
			// It gets the full time again once that's back.
			e.waiting, e.since = blocker, now
			continue
		}
		if now.Sub(e.since) < patienceFor(l.cond) {
			continue
		}
		switch {
		case l.cond == missing:
			w.fail(b.ID, title, e, "Its container is gone, so there's nothing to restart.")
		case s.Recovery.Off:
			w.fail(b.ID, title, e, upper(was(l.cond))+", and automatic restarts are turned off.")
			e.Untried = true
		case len(within(e.Restarts, now, restartWindow)) >= maxRestarts:
			w.fail(b.ID, title, e, fmt.Sprintf("It was restarted %d times in %d hours and broke again each time.", maxRestarts, int(restartWindow.Hours())))
		default:
			out = append(out, b)
		}
	}
	w.save()
	return out
}

func patienceFor(c condition) time.Duration {
	if c == stopped {
		return stoppedPatience
	}
	return patience
}

// entry needs w.mu.
func (w *Watch) entry(id string) *entry {
	e := w.entries[id]
	if e == nil {
		e = &entry{count: -1, now: unknown}
		w.entries[id] = e
	}
	return e
}

func within(times []time.Time, now time.Time, d time.Duration) []time.Time {
	var out []time.Time
	for _, t := range times {
		if now.Sub(t) < d {
			out = append(out, t)
		}
	}
	// A bridge that never stops crashing shouldn't fill the file.
	return out[max(0, len(out)-500):]
}

// revive starts a job that restarts a bridge. It returns false when another
// job is in the way.
func (w *Watch) revive(b settings.Bridge) bool {
	title := w.server.BridgeTitle(b)
	w.mu.Lock()
	e := w.entry(b.ID)
	e.reviving = true
	before, oom := e.now, e.oom
	w.mu.Unlock()

	j, err := w.jobs.Start("Restart "+b.ID+" because it stopped working", func(ctx context.Context, log func(string, ...any)) error {
		// Saved first, so that not even Honeycomb crashing makes this a loop.
		w.mu.Lock()
		w.entry(b.ID).Restarts = append(w.entry(b.ID).Restarts, w.now())
		w.save()
		w.mu.Unlock()

		did, err := w.server.ReviveBridge(ctx, b.ID, log)

		w.mu.Lock()
		defer w.mu.Unlock()
		defer w.save()
		e := w.entry(b.ID)
		e.reviving, e.crashed, e.oom = false, false, false
		switch {
		case err != nil:
			w.fail(b.ID, title, e, upper(was(before))+", and restarting it didn't help."+space(memory(oom)))
		case did:
			e.since, e.good = time.Time{}, w.now()
			w.add(b.ID, title, "restarted", upper(was(before))+"."+space(memory(oom)), true)
		default:
			// Fixed by itself or turned off in the meantime.
			e.Restarts = e.Restarts[:max(0, len(e.Restarts)-1)]
		}
		return err
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.entry(b.ID).reviving = false
		return false
	}
	w.job = j.ID
	return true
}

// fail leaves a bridge for a person. It needs w.mu.
func (w *Watch) fail(id, title string, e *entry, why string) {
	e.Failed, e.Why = true, why
	w.add(id, title, "failed", why, true)
}

// add logs an event, and tells the admin too if tell is set. It needs w.mu.
func (w *Watch) add(id, title, kind, text string, tell bool) {
	ev := Event{Time: w.now(), Bridge: id, Title: title, Kind: kind, Text: text}
	w.events = append(w.events, ev)
	w.events = w.events[max(0, len(w.events)-keepEvents):]
	if s := w.settings.Get(); tell && !s.Alerts.Off && s.AdminUser != "" {
		w.outbox = append(w.outbox, notice{Event: ev, Reason: text})
		w.outbox = w.outbox[max(0, len(w.outbox)-keepEvents):]
	}
}

// deliver sends the admin what they haven't been told yet, oldest first.
func (w *Watch) deliver(ctx context.Context) {
	if !w.telling.TryLock() {
		return
	}
	defer w.telling.Unlock()
	for ctx.Err() == nil {
		s := w.settings.Get()
		w.mu.Lock()
		w.outbox = slices.DeleteFunc(w.outbox, func(n notice) bool {
			return s.Alerts.Off || s.AdminUser == "" || w.now().Sub(n.Time) > staleAfter
		})
		if len(w.outbox) == 0 || w.now().Sub(w.untold) < tellAgain {
			w.save()
			w.mu.Unlock()
			return
		}
		n := w.outbox[0]
		w.mu.Unlock()
		if err := w.tell(ctx, s.AdminUser, n.content()); err != nil {
			if ctx.Err() == nil {
				log.Printf("Bridge monitor: telling %s about %s: %v", s.AdminUser, n.Bridge, err)
			}
			w.mu.Lock()
			w.untold = w.now()
			w.mu.Unlock()
			return
		}
		w.mu.Lock()
		if len(w.outbox) > 0 && w.outbox[0] == n {
			w.outbox = w.outbox[1:]
		}
		w.save()
		w.mu.Unlock()
	}
}

// Restarted is for when a person restarted a bridge, and it came back.
func (w *Watch) Restarted(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e := w.entries[id]; e != nil {
		e.Failed, e.Why, e.Untried, e.Restarts, e.since = false, "", false, nil, time.Time{}
		w.save()
	}
}

// Rebuilt is for when a person rebuilt a bridge, or tried to.
func (w *Watch) Rebuilt(id string, err error) {
	s := w.settings.Get()
	b, ok := s.Bridge(id)
	if !ok || !b.Enabled {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.entry(id)
	e.adopt, e.since, e.crashed, e.oom = true, time.Time{}, false, false
	title := w.server.BridgeTitle(*b)
	if err != nil {
		// Whoever did it is looking at why.
		e.Failed, e.Untried, e.Why = true, false, "Rebuilding it didn't help either."
		w.add(id, title, "failed", e.Why, false)
	} else {
		e.Failed, e.Untried, e.Why, e.Restarts = false, false, "", nil
		w.add(id, title, "rebuilt", "", false)
	}
	w.save()
}

// SetAuto turns automatic restarts on or off.
func (w *Watch) SetAuto(on bool) error {
	if _, err := w.settings.Update(func(cur *settings.Settings) error { cur.Recovery.Off = !on; return nil }); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.entries {
		if on && e.Untried {
			e.Failed, e.Untried, e.Why = false, false, ""
		}
	}
	w.save()
	return nil
}

// record adds to the graphs. It needs w.mu.
func (w *Watch) record(seen map[string]look, now time.Time) {
	for name := range w.series {
		if _, ok := seen[name]; !ok {
			delete(w.series, name)
		}
	}
	for name, l := range seen {
		sr := w.series[name]
		if sr == nil {
			sr = &series{}
			w.series[name] = sr
		}
		sr.points = slices.DeleteFunc(sr.points, func(p Point) bool { return p[0] < float64(now.Add(-history).UnixMilli()) })
		if !l.counted {
			sr.lastAt = time.Time{}
			continue
		}
		if p, ok := rates(sr.last, l.stats, l.at.Sub(sr.lastAt)); ok && !sr.lastAt.IsZero() && sr.started == l.started {
			p[0] = float64(l.at.UnixMilli())
			sr.points = append(sr.points, p)
		}
		sr.last, sr.lastAt, sr.started = l.stats, l.at, l.started
	}
}

// rates works out what was used between two readings. ok is false when they
// can't be compared.
func rates(a, b docker.Counters, d time.Duration) (p Point, ok bool) {
	if d <= 0 || b.CPU < a.CPU || b.System < a.System {
		return p, false
	}
	if b.System > a.System {
		p[1] = math.Round(float64(b.CPU-a.CPU)/float64(b.System-a.System)*float64(b.Cores)*10000) / 100
	}
	p[2] = float64(b.MemBytes)
	for i, c := range [][2]uint64{{a.NetIn, b.NetIn}, {a.NetOut, b.NetOut}, {a.DiskRead, b.DiskRead}, {a.DiskWrite, b.DiskWrite}} {
		// A disk or network that went away takes its count along.
		if c[1] > c[0] {
			p[3+i] = math.Round(float64(c[1]-c[0]) / d.Seconds())
		}
	}
	return p, true
}

// Service is one row of the page.
type Service struct {
	// Name is the service's, and Bridge the bridge's ID if it is one.
	Name   string `json:"name"`
	Bridge string `json:"bridge,omitempty"`
	Title  string `json:"title"`
	// Status is ok, starting, down, waiting, restarting, failed, off or
	// unknown.
	Status string `json:"status"`
	// Detail explains a status that isn't ok.
	Detail string `json:"detail,omitempty"`
	// RestartAt is when a bridge that's down will be restarted.
	RestartAt time.Time `json:"restartAt,omitzero"`
	StartedAt string    `json:"startedAt,omitempty"`
	// Restarts and Crashes are for the last 24 hours.
	Restarts int     `json:"restarts"`
	Crashes  int     `json:"crashes"`
	Points   []Point `json:"points"`
}

// View is the whole page.
type View struct {
	Now      time.Time `json:"now"`
	Auto     bool      `json:"auto"`
	Cores    int       `json:"cores"`
	Services []Service `json:"services"`
	Events   []Event   `json:"events"`
}

// View describes everything now, with the graphs' points from after since (in
// milliseconds). Asking makes the next looks follow each other quickly.
func (w *Watch) View(since float64) View {
	s := w.settings.Get()
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if now.Sub(w.open) >= liveFor {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	w.open = now
	out := View{Now: now, Auto: !s.Recovery.Off, Services: []Service{}, Events: slices.Clone(w.events)}
	slices.Reverse(out.Events)
	if out.Events == nil {
		out.Events = []Event{}
	}
	row := func(name, title string) Service {
		l, ok := w.infos[name]
		v := Service{Name: name, Title: title, Status: "unknown", StartedAt: l.started, Points: []Point{}}
		if ok {
			v.Status, v.Detail = plain(l)
		}
		if l.counted {
			out.Cores = max(out.Cores, l.stats.Cores)
		}
		if l.cond != healthy && l.cond != starting && l.cond != unhealthy {
			v.StartedAt = ""
		}
		if sr := w.series[name]; sr != nil {
			for _, p := range sr.points {
				if p[0] > since {
					v.Points = append(v.Points, p)
				}
			}
		}
		return v
	}
	for _, b := range s.Bridges {
		v := row(service(b.ID), w.server.BridgeTitle(b))
		v.Bridge = b.ID
		e := w.entries[b.ID]
		switch {
		case !b.Enabled:
			v.Status, v.Detail = "off", ""
		case e == nil || e.now == unknown:
		default:
			v.Restarts, v.Crashes = len(within(e.Restarts, now, day)), len(within(e.Crashes, now, day))
			switch {
			case e.reviving:
				v.Status, v.Detail = "restarting", "Honeycomb is restarting it."
			case e.now == healthy:
			case e.Failed:
				v.Status, v.Detail = "failed", e.Why
			case e.waiting != "":
				v.Status, v.Detail = "waiting", e.waiting+" has to work first."
			case !s.Recovery.Off && e.now != missing && !e.since.IsZero() && e.now != starting:
				v.RestartAt = e.since.Add(patienceFor(e.now))
			}
		}
		out.Services = append(out.Services, v)
	}
	for _, c := range core {
		out.Services = append(out.Services, row(c.name, c.title))
	}
	return out
}

// plain is a container's status without what's known about it from before.
func plain(l look) (status, detail string) {
	switch l.cond {
	case healthy:
		return "ok", ""
	case starting:
		return "starting", ""
	case unknown:
		if l.err != nil {
			return "unknown", "Docker doesn't answer: " + strings.TrimSpace(l.err.Error())
		}
		return "unknown", ""
	}
	return "down", upper(was(l.cond)) + "."
}
