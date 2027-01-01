// Package alerts notices when a bridge signs someone out or stops working,
// and tells that person in a chat, so messages don't go missing in silence.
package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

// Login is one account on a bridge, as the bridge describes it.
type Login struct {
	ID, Name string
	// State is mautrix's bridge state, e.g. CONNECTED or BAD_CREDENTIALS.
	State string
	// Message explains the state, when the bridge does.
	Message string
	// UserAction is what the bridge says would help, e.g. OPEN_NATIVE.
	UserAction string
}

// Server is what alerts need from the rest of Honeycomb.
type Server interface {
	// BridgeUsers lists who has logged in to each bridge, by bridge ID.
	BridgeUsers(ctx context.Context) (map[string][]string, error)
	// BridgeUp reports whether a bridge's container is running and healthy.
	BridgeUp(ctx context.Context, id string) (bool, error)
	// BridgeTitle is the bridge's name for people.
	BridgeTitle(b settings.Bridge) string
	AccountClosed(ctx context.Context, user string) bool
	// SendNotice sends user a message in their chat with Honeycomb. room is
	// the chat used last time, if any. It returns the one used now.
	SendNotice(ctx context.Context, user, room string, content map[string]any) (string, error)
}

// Problem is what's wrong with a login. The later ones matter more.
type Problem int

const (
	OK Problem = iota
	// Disconnected: the bridge can't reach the network and keeps trying.
	Disconnected
	// Stopped: the bridge itself isn't running.
	Stopped
	// NeedsAction: the network wants something done in its own app.
	NeedsAction
	// SignedOut: only signing in again helps.
	SignedOut
)

// askTimeout is how long a bridge gets to answer. Tests shorten it.
var askTimeout = 10 * time.Second

// names are what apps get. Nectar reads them, so they can't change.
var names = map[Problem]string{
	OK: "connected", Disconnected: "disconnected", Stopped: "stopped", NeedsAction: "needs_action", SignedOut: "signed_out",
}

func (p Problem) MarshalText() ([]byte, error) { return []byte(names[p]), nil }

func (p *Problem) UnmarshalText(b []byte) error {
	for k, v := range names {
		if v == string(b) {
			*p = k
			return nil
		}
	}
	return fmt.Errorf("unknown problem %q", b)
}

// patience is how long a problem must last before anyone hears of it.
// Bridges reconnect by themselves, and restart for updates.
var patience = map[Problem]time.Duration{
	Disconnected: 30 * time.Minute,
	Stopped:      10 * time.Minute,
	NeedsAction:  2 * time.Minute,
	SignedOut:    2 * time.Minute,
}

const (
	interval = time.Minute
	// usersEvery is how often to look for logins made outside Honeycomb,
	// such as with the bridge's bot. That starts a container, so not often.
	usersEvery = time.Hour
	// gap is how long a login can go unheard of before what was known about
	// it is out of date, and its problems start from scratch.
	gap = 5 * time.Minute
	// quiet is how long a connection that comes and goes is left alone after
	// an alert about it.
	quiet = 6 * time.Hour
	// goneFor is how long a login that a bridge dropped is remembered after
	// telling its owner. They may have meant to log out.
	goneFor = 3 * 24 * time.Hour
	// trust is how long to go by the bridge's database when that still has a
	// login the bridge says is gone.
	trust = time.Hour
	// holdFor is how long to put it down to the server's own connection when
	// every bridge is cut off at once.
	holdFor = 3 * time.Hour
	// ContentKey holds the alert's details for apps, next to the text.
	ContentKey = "net.hive.honeycomb.bridge_alert"
)

// entry follows one login, or a whole bridge for one person (Login is empty).
type entry struct {
	Bridge string `json:"bridge"`
	User   string `json:"user"`
	Login  string `json:"login,omitempty"`
	Name   string `json:"name,omitempty"`
	// Told is the problem the person was last told about, and hasn't been
	// told is over.
	Told   Problem   `json:"told"`
	ToldAt time.Time `json:"toldAt,omitzero"`
	// DroppedAt is when they were last told about a lost connection.
	DroppedAt time.Time `json:"droppedAt,omitzero"`

	now     Problem
	since   time.Time
	heard   time.Time
	message string
	// stillThere is when the database last had a login the bridge didn't.
	stillThere time.Time
}

type key struct{ bridge, user, login string }

func (e *entry) key() key { return key{e.Bridge, e.User, e.Login} }

// Monitor checks the bridges every minute.
type Monitor struct {
	settings *settings.Store
	server   Server
	// logins asks a bridge for a person's accounts.
	logins func(ctx context.Context, b settings.Bridge, user string) ([]Login, error)
	path   string
	now    func() time.Time

	// send keeps two messages from each making a chat for the same person.
	send sync.Mutex

	mu      sync.Mutex
	entries map[key]*entry
	users   map[string]map[string]bool // bridge → people on it; true once they're known to have a login
	rooms   map[string]string          // person → their chat with Honeycomb
	forgot  map[key]time.Time          // logins disconnected on purpose
	watched map[key]time.Time          // sign-ins through Honeycomb
	offline time.Time                  // since when every bridge is cut off
	saved   []byte
}

type file struct {
	Rooms   map[string]string `json:"rooms"`
	Entries []*entry          `json:"entries"`
}

// New makes a monitor that keeps what people were told in the file at path.
func New(st *settings.Store, server Server, path string, logins func(context.Context, settings.Bridge, string) ([]Login, error)) (*Monitor, error) {
	m := &Monitor{settings: st, server: server, logins: logins, path: path, now: time.Now}
	return m, m.load()
}

func (m *Monitor) load() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries, m.users, m.rooms = map[key]*entry{}, map[string]map[string]bool{}, map[string]string{}
	m.forgot, m.watched = map[key]time.Time{}, map[key]time.Time{}
	m.saved = nil
	data, err := os.ReadFile(m.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		// Only what was said before, so start over rather than not at all.
		log.Printf("Bridge alerts: reading %s: %v", filepath.Base(m.path), err)
		return nil
	}
	if f.Rooms != nil {
		m.rooms = f.Rooms
	}
	for _, e := range f.Entries {
		m.entries[e.key()] = e
		m.watch(e.Bridge, e.User, true)
	}
	return nil
}

// save needs m.mu.
func (m *Monitor) save() {
	f := file{Rooms: m.rooms, Entries: []*entry{}}
	for _, e := range m.entries {
		f.Entries = append(f.Entries, e)
	}
	slices.SortFunc(f.Entries, func(a, b *entry) int {
		return strings.Compare(a.Bridge+"\n"+a.User+"\n"+a.Login, b.Bridge+"\n"+b.User+"\n"+b.Login)
	})
	data, err := json.MarshalIndent(f, "", "  ")
	// Most checks change nothing, and writing would wake sleeping disks.
	if err == nil && !bytes.Equal(data, m.saved) {
		if err = settings.WriteFileAtomic(m.path, data, 0o600); err == nil {
			m.saved = data
		}
	}
	if err != nil {
		log.Printf("Bridge alerts: saving: %v", err)
	}
}

// watch needs m.mu.
func (m *Monitor) watch(bridge, user string, hasLogin bool) {
	if m.users[bridge] == nil {
		m.users[bridge] = map[string]bool{}
	}
	m.users[bridge][user] = m.users[bridge][user] || hasLogin
}

// Watch looks for user's logins on a bridge from now on. Call it when they
// sign in.
func (m *Monitor) Watch(bridge, user string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.watch(bridge, user, false)
	m.watched[key{bridge: bridge, user: user}] = m.now()
}

// Forget drops a login its owner disconnected on purpose.
func (m *Monitor) Forget(bridge, user, login string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := key{bridge, user, login}
	m.forgot[k] = m.now()
	delete(m.entries, k)
	m.save()
}

// Run checks until ctx ends.
func (m *Monitor) Run(ctx context.Context) {
	t := time.NewTicker(interval)
	defer t.Stop()
	var listed time.Time
	restored := !m.settings.Get().SetupComplete
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s := m.settings.Get()
		if !s.SetupComplete {
			restored = true
			continue
		}
		if restored {
			// Setup may have been a backup being restored, with this file in it.
			if err := m.load(); err != nil {
				log.Printf("Bridge alerts: %v", err)
			}
			restored = false
		}
		if s.Alerts.Off || len(s.EnabledBridges()) == 0 {
			continue
		}
		if time.Since(listed) > usersEvery {
			if err := m.findUsers(ctx); err != nil {
				if ctx.Err() == nil {
					log.Printf("Bridge alerts: listing who uses the bridges: %v", err)
				}
			} else {
				listed = time.Now()
			}
		}
		m.check(ctx)
	}
}

func (m *Monitor) findUsers(ctx context.Context) error {
	found, err := m.server.BridgeUsers(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for bridge, users := range found {
		for _, u := range users {
			m.watch(bridge, u, true)
		}
	}
	return nil
}

// problemOf reads a bridge's own state. known is false when it says nothing
// either way.
func problemOf(l Login) (p Problem, known bool) {
	switch l.State {
	case "CONNECTED", "BACKFILLING":
		return OK, true
	case "BAD_CREDENTIALS":
		if l.UserAction == "OPEN_NATIVE" {
			return NeedsAction, true
		}
		return SignedOut, true
	case "UNKNOWN_ERROR", "TRANSIENT_DISCONNECT", "CONNECTING":
		if l.UserAction == "OPEN_NATIVE" {
			return NeedsAction, true
		}
		return Disconnected, true
	}
	return OK, false
}

type answer struct {
	bridge  settings.Bridge
	user    string
	logins  []Login
	err     error
	stopped bool
}

// ask gets every watched person's logins from the bridges.
func (m *Monitor) ask(ctx context.Context, s settings.Settings) []answer {
	var out []answer
	m.mu.Lock()
	for _, b := range s.EnabledBridges() {
		for u := range m.users[b.ID] {
			if strings.HasSuffix(u, ":"+s.ServerName) {
				out = append(out, answer{bridge: b, user: u})
			}
		}
	}
	m.mu.Unlock()
	// A bridge that hangs only holds up its own answers.
	type line struct {
		slots chan struct{}
		hung  atomic.Bool
	}
	lines := map[string]*line{}
	for _, b := range s.EnabledBridges() {
		lines[b.ID] = &line{slots: make(chan struct{}, 4)}
	}
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() {
			a := &out[i]
			l := lines[a.bridge.ID]
			l.slots <- struct{}{}
			defer func() { <-l.slots }()
			if l.hung.Load() {
				a.err = context.DeadlineExceeded
			} else {
				asking, cancel := context.WithTimeout(ctx, askTimeout)
				a.logins, a.err = m.logins(asking, a.bridge, a.user)
				cancel()
			}
			if a.err == nil {
				return
			}
			if errors.Is(a.err, context.DeadlineExceeded) {
				l.hung.Store(true)
			}
			// Honeycomb not getting through isn't the bridge being down, so
			// Docker has the last word.
			looking, cancel := context.WithTimeout(ctx, askTimeout)
			defer cancel()
			up, err := m.server.BridgeUp(looking, a.bridge.ID)
			a.stopped = err == nil && !up
		})
	}
	wg.Wait()
	return out
}

type alert struct {
	key
	name    string
	title   string
	problem Problem
	message string
	// gone means the bridge doesn't list the login any more.
	gone bool
}

func (m *Monitor) check(ctx context.Context) {
	s := m.settings.Get()
	asked := m.now()
	answers := m.ask(ctx, s)
	if ctx.Err() != nil {
		return
	}
	for _, a := range m.update(s, asked, answers) {
		if a.gone && a.problem == SignedOut && !m.confirmGone(ctx, a.key) {
			continue
		}
		m.tell(ctx, a)
	}
}

// confirmGone checks with the bridge's database that it dropped a login. The
// bridge can also leave one out because it couldn't connect it.
func (m *Monitor) confirmGone(ctx context.Context, k key) bool {
	users, err := m.server.BridgeUsers(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Bridge alerts: checking %s's sign-in on %s: %v", k.user, k.bridge, err)
		}
		return false
	}
	if !slices.Contains(users[k.bridge], k.user) {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.entries[k]; e != nil {
		e.stillThere = m.now()
	}
	return false
}

// update takes in what the bridges said and returns who to tell what.
func (m *Monitor) update(s settings.Settings, asked time.Time, answers []answer) []alert {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for k := range m.entries {
		if b, ok := s.Bridge(k.bridge); !ok || !b.Enabled {
			delete(m.entries, k)
		}
	}
	for id := range m.users {
		if _, ok := s.Bridge(id); !ok {
			delete(m.users, id)
		}
	}
	// Only what was heard this time can raise an alert.
	heard, gone := map[key]*entry{}, map[key]bool{}
	set := func(k key, name string, p Problem, message string) {
		if m.forgot[k].Before(asked) {
			delete(m.forgot, k)
			heard[k] = m.set(k, name, p, message, now)
		}
	}
	for _, a := range answers {
		id := a.bridge.ID
		whole := key{id, a.user, ""}
		if a.stopped {
			if m.users[id][a.user] {
				set(whole, "", Stopped, "")
			}
			continue
		}
		if a.err != nil {
			continue
		}
		if m.entries[whole] != nil {
			set(whole, "", OK, "")
		}
		seen := map[string]bool{}
		for _, l := range a.logins {
			if l.State == "LOGGED_OUT" {
				continue
			}
			seen[l.ID] = true
			m.watch(id, a.user, true)
			if p, known := problemOf(l); known {
				set(key{id, a.user, l.ID}, l.Name, p, l.Message)
			}
		}
		kept := len(seen) > 0
		for k, e := range m.entries {
			if k.bridge != id || k.user != a.user || k.login == "" || seen[k.login] {
				continue
			}
			if len(seen) == 0 && forgetsLogins(a.bridge) {
				// These drop the account when the network signs it out, the
				// same as when its owner does with the bot.
				if e.Told == SignedOut && now.Sub(e.ToldAt) > goneFor {
					delete(m.entries, k)
					continue
				}
				p := SignedOut
				if now.Sub(e.stillThere) < trust {
					p = Disconnected
				}
				gone[k] = true
				set(k, e.Name, p, "")
				kept = true
			} else {
				delete(m.entries, k)
			}
		}
		if !kept && !m.watched[whole].After(asked) {
			delete(m.users[id], a.user)
			delete(m.watched, whole)
		}
	}

	hold := m.checkOffline(heard, now)
	var out []alert
	for k, e := range heard {
		b, _ := s.Bridge(k.bridge)
		if b == nil || m.entries[k] != e {
			continue
		}
		a := alert{key: k, name: e.Name, title: m.server.BridgeTitle(*b), problem: e.now, message: e.message, gone: gone[k]}
		switch {
		case e.now == OK:
			if e.Told != OK {
				out = append(out, a)
			}
		case e.now <= e.Told || now.Sub(e.since) < patience[e.now]:
		case e.now == Stopped && k.user == s.AdminUser:
			// Package watch tells the admin about the bridges themselves,
			// with what was tried already.
		case e.now == Disconnected && hold:
		case e.now == Disconnected && now.Sub(e.DroppedAt) < quiet:
		default:
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b alert) int {
		return strings.Compare(a.user+"\n"+a.title+"\n"+a.name, b.user+"\n"+b.title+"\n"+b.name)
	})
	m.save()
	return out
}

// checkOffline reports whether to say nothing about lost connections for now,
// because every bridge lost its at once. That's the server's own connection,
// and a message about it couldn't leave the server anyway.
func (m *Monitor) checkOffline(heard map[key]*entry, now time.Time) bool {
	if allDisconnected(heard) {
		if m.offline.IsZero() {
			m.offline = now
		}
		return now.Sub(m.offline) < holdFor
	}
	if !m.offline.IsZero() {
		// Back online, so the bridges get a fresh chance to reconnect.
		m.offline = time.Time{}
		for _, e := range m.entries {
			if e.now == Disconnected {
				e.since = now
			}
		}
	}
	return false
}

// allDisconnected reports whether two or more bridges are all cut off from
// their networks. Signed-out logins don't say either way.
func allDisconnected(heard map[key]*entry) bool {
	cut := map[string]bool{}
	for k, e := range heard {
		switch {
		case k.login == "" || e.now > Stopped:
		case e.now != Disconnected:
			return false
		default:
			cut[k.bridge] = true
		}
	}
	return len(cut) > 1
}

func (m *Monitor) set(k key, name string, p Problem, message string, now time.Time) *entry {
	e := m.entries[k]
	if e == nil {
		e = &entry{Bridge: k.bridge, User: k.user, Login: k.login}
		m.entries[k] = e
	}
	if e.now != p || now.Sub(e.heard) > gap {
		e.now, e.since = p, now
	}
	e.heard = now
	if name != "" {
		e.Name = name
	}
	e.message = message
	return e
}

func (m *Monitor) tell(ctx context.Context, a alert) {
	if m.server.AccountClosed(ctx, a.user) {
		return
	}
	if err := m.notify(ctx, a.user, a.content()); err != nil {
		if ctx.Err() == nil {
			log.Printf("Bridge alerts: telling %s about %s: %v", a.user, a.bridge, err)
		}
		return // still untold, so the next check tries again
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.entries[a.key]; e != nil {
		e.Told = a.problem
		if a.problem != OK {
			e.ToldAt = m.now()
		}
		if a.problem == Disconnected {
			e.DroppedAt = e.ToldAt
		}
		m.save()
	}
}

func (m *Monitor) notify(ctx context.Context, user string, content map[string]any) error {
	m.send.Lock()
	defer m.send.Unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	m.mu.Lock()
	room := m.rooms[user]
	m.mu.Unlock()
	used, err := m.server.SendNotice(ctx, user, room, content)
	if used != "" && used != room {
		m.mu.Lock()
		m.rooms[user] = used
		m.save()
		m.mu.Unlock()
	}
	return err
}

// Send gives user a message of somebody else's making, in the same chat.
func (m *Monitor) Send(ctx context.Context, user string, content map[string]any) error {
	return m.notify(ctx, user, content)
}

// Test sends user a message that looks like an alert.
func (m *Monitor) Test(ctx context.Context, user string) error {
	return m.notify(ctx, user, map[string]any{
		"msgtype":  "m.text",
		"body":     "This is a test. If a bridge signs you out or stops working, you'll hear about it here.",
		ContentKey: map[string]any{"version": 1, "problem": "test"},
	})
}

// Current is a problem as the Bridges page shows it.
type Current struct {
	Bridge  string    `json:"bridge"`
	User    string    `json:"user"`
	Name    string    `json:"name"`
	Problem Problem   `json:"problem"`
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since"`
}

// Problems lists what's wrong with people's logins at the moment. A stopped
// bridge isn't in it; the Bridges page shows those itself.
func (m *Monitor) Problems() []Current {
	out := []Current{}
	if m == nil || m.settings.Get().Alerts.Off {
		return out
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for k, e := range m.entries {
		if k.login != "" && e.now != OK && now.Sub(e.heard) < gap {
			out = append(out, Current{k.bridge, k.user, e.Name, e.now, e.message, e.since})
		}
	}
	slices.SortFunc(out, func(a, b Current) int {
		return strings.Compare(a.Bridge+"\n"+a.User+"\n"+a.Name, b.Bridge+"\n"+b.User+"\n"+b.Name)
	})
	return out
}
