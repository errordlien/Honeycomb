// Package browser runs a web browser for each person whose app asks for one, so
// that a model can use websites for them while they watch, or step in.
//
// Each person has a browser of their own, in its own container and on its own
// network, with its own cookies and sign-ins. It starts when it's needed and stops
// when nobody has used it for a while; those stay, encrypted (shelf.go). The
// network leads nowhere but to Honeycomb, which lets the browser out to the
// public internet and nowhere else (internal/gate).
//
// Searching and reading pages for a question needs none of that, so it gets a
// browser of another kind: a new one for each question, with nothing in it, that
// shares nothing with the person's own and is thrown away afterwards (Search).
//
// Apps drive it with the Chrome DevTools Protocol. Honeycomb passes that on
// without looking into it: it's the person's own browser, and the container is
// what keeps it in.
package browser

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/errordlien/honeycomb/internal/box"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/gate"
	"github.com/errordlien/honeycomb/internal/images"
)

// searchWait is how long a question waits for room. Only tests change it.
var searchWait = time.Minute

// Image is the browser's.
func Image() string { return images.Get("browser") }

const (
	label = "net.hive.honeycomb.browser"

	// AtOnce is how many people can use one at the same time.
	AtOnce = 4
	// idleFor is how long one waits for its person to come back.
	idleFor = 10 * time.Minute
	// showFor is the same for one that shows an app.
	showFor = time.Minute
	// MaxKept is how much a person's browser may keep, which is in memory while it runs.
	MaxKept = 768 << 20

	memory = 2<<30 + MaxKept
	uid    = 1000
	port   = "9222"
	// gatePort is where its way out is.
	gatePort = "3128"
	// searchesAtOnce is how many browsers for a question run at the same time, and
	// searchesEach how many of those for one person.
	searchesAtOnce = 4
	searchesEach   = 2
	searchMemory   = 1536 << 20
	// searchFor is how long one question may take.
	searchFor = 20 * time.Minute

	// maxMessage is for a picture of a page, as base64.
	maxMessage = 32 << 20
)

// BadRequest is something the person can be told as it is.
type BadRequest string

func (b BadRequest) Error() string { return string(b) }

// ErrBusy is for when too many people have one open.
const ErrBusy = BadRequest("other people are using all the browsers this server runs at once. Try again in a few minutes")

// ErrSearching is for when too many questions are being looked into.
const ErrSearching = BadRequest("this server is already looking into as many questions as it can at once. Try again in a minute")

// ErrShowing is for when too many apps are being shown.
const ErrShowing = BadRequest("this server is already showing as many apps as it can at once. Close another one first")

// Docker is what it needs of the Docker client.
type Docker interface {
	Create(ctx context.Context, spec docker.ContainerSpec) (string, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, timeout time.Duration) error
	Remove(ctx context.Context, id string) error
	List(ctx context.Context) ([]docker.ContainerSummary, error)
	Inspect(ctx context.Context, id string) (*docker.ContainerInfo, error)
	CreateClosedNetwork(ctx context.Context, name string, labels map[string]string) error
	ConnectNetwork(ctx context.Context, network, container string, aliases ...string) error
	DisconnectNetwork(ctx context.Context, network, container string) error
	RemoveNetwork(ctx context.Context, name string) error
	Networks(ctx context.Context, label string) ([]string, error)
}

// Runner runs the browsers.
type Runner struct {
	docker Docker
	// self gives Honeycomb's own container, which joins each browser's network.
	self func() string
	// local is where what they keep is, and brief what it's encrypted with for
	// someone who brought no key. That one goes when this stops.
	local string
	brief []byte

	mu     sync.Mutex
	people map[string]*one
	// own are Honeycomb's addresses on the browsers' networks.
	own map[string]bool
	// out is how the gate gets to a site. Only tests change it.
	out func(ctx context.Context, network, address string) (net.Conn, error)
	// bare is set once Chromium's own sandbox turned out not to work here.
	bare bool
}

// one person's browser.
type one struct {
	name string // from the person's Matrix ID, which it doesn't give away
	// asker is who it searches for, by such a name. Then it's for one question, and
	// nothing goes into it or is kept. Otherwise it's blank.
	asker string
	// window is where the gate of one that shows an app lets it go. Nothing else
	// has one.
	window func(ctx context.Context, network, address string) (net.Conn, error)

	// turn is held while it starts or stops.
	turn sync.Mutex
	// The rest is guarded by Runner.mu, and only changes with turn held too.
	// up is from when it begins to start until it has stopped.
	up          bool
	id, ip, own string
	door        net.Listener
	shelf       *shelf
	// key is what its things are encrypted with, or nil if nobody brought one.
	key   []byte
	users map[*websocket.Conn]bool
	timer *time.Timer
	// era tells an old timer from the one that counts.
	era int
}

// New keeps people's things below local.
func New(d Docker, self func() string, local string) *Runner {
	return &Runner{docker: d, self: self, local: local, brief: box.NewKey(), people: map[string]*one{}, own: map[string]bool{}, out: gate.Outside.DialContext}
}

func labels() map[string]string { return map[string]string{docker.ManagedLabel: "true", label: "true"} }

func nameOf(user string) string {
	sum := sha256.Sum256([]byte("browser of " + user))
	return hex.EncodeToString(sum[:])[:24]
}

func (o *one) container() string { return "honeycomb-browser-" + o.name }

// NetworkOf is the name of a person's container, and of its network.
func NetworkOf(user string) string { return "honeycomb-browser-" + nameOf(user) }

// Clean stops what's left from before Honeycomb last stopped.
func (r *Runner) Clean(ctx context.Context) {
	for _, old := range []string{"*" + briefly, "*.next"} {
		left, _ := filepath.Glob(filepath.Join(r.local, old))
		for _, path := range left {
			os.Remove(path)
		}
	}
	all, err := r.docker.List(ctx)
	if err != nil {
		return
	}
	for _, c := range all {
		if c.Labels[docker.ManagedLabel] == "true" && c.Labels[label] == "true" {
			r.docker.Remove(ctx, c.ID)
		}
	}
	networks, _ := r.docker.Networks(ctx, label)
	for _, n := range networks {
		if self := r.self(); self != "" {
			r.docker.DisconnectNetwork(ctx, n, self)
		}
		r.docker.RemoveNetwork(ctx, n)
	}
}

// StopAll stops every browser, for when this is turned off.
func (r *Runner) StopAll(ctx context.Context) {
	r.mu.Lock()
	all := []*one{}
	for _, o := range r.people {
		all = append(all, o)
	}
	r.mu.Unlock()
	var busy sync.WaitGroup
	for _, o := range all {
		busy.Go(func() {
			o.turn.Lock()
			defer o.turn.Unlock()
			r.stop(ctx, o)
		})
	}
	busy.Wait()
}

// Forget stops a person's browser and deletes all it kept: every sign-in.
func (r *Runner) Forget(ctx context.Context, user string) error {
	o := r.of(user)
	o.turn.Lock()
	defer o.turn.Unlock()
	r.stop(ctx, o)
	at := filepath.Join(r.local, o.name)
	if err := errors.Join(remove(at+".box"), remove(at+briefly), os.RemoveAll(at)); err != nil {
		return fmt.Errorf("couldn't delete what the browser kept: %w", err)
	}
	return nil
}

func (r *Runner) of(user string) *one {
	name := nameOf(user)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.people[name] == nil {
		r.people[name] = &one{name: name, users: map[*websocket.Conn]bool{}}
	}
	return r.people[name]
}

// Strong reports whether Chromium's own sandbox is in use, as far as is known.
func (r *Runner) Strong() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.bare
}

// Connect opens a line to a person's browser, and starts that if it isn't
// running. It counts as used until release is called. What it keeps is encrypted
// with key, and only lasts until Honeycomb stops if that's nil.
func (r *Runner) Connect(ctx context.Context, user string, key []byte) (line *websocket.Conn, release func(), err error) {
	return r.join(ctx, r.of(user), key)
}

func (r *Runner) join(ctx context.Context, o *one, key []byte) (line *websocket.Conn, release func(), err error) {
	o.turn.Lock()
	defer o.turn.Unlock()
	if key != nil {
		r.mu.Lock()
		o.key = key
		r.mu.Unlock()
	}
	if o.id != "" {
		if line, err = r.dial(ctx, o); err != nil {
			if ctx.Err() != nil {
				return nil, nil, err
			}
			// It crashed, or ran out of memory.
			r.stop(ctx, o)
		}
	}
	if o.id == "" {
		if line, err = r.start(ctx, o); err != nil {
			return nil, nil, err
		}
	}
	r.mu.Lock()
	o.users[line] = true
	o.era++
	if o.timer != nil {
		o.timer.Stop()
	}
	r.mu.Unlock()
	var once sync.Once
	return line, func() {
		once.Do(func() {
			line.CloseNow()
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(o.users, line)
			if len(o.users) > 0 || o.id == "" {
				return
			}
			o.era++
			era := o.era
			wait := idleFor
			if o.window != nil {
				wait = showFor
			}
			o.timer = time.AfterFunc(wait, func() { r.rest(o, era) })
		})
	}, nil
}

// Search starts a new browser for one question and opens a line to it. It knows
// nothing of whoever asks: no cookies, no sign-ins, nothing from the one before.
// It's in a container and on a network of its own, and all of it is gone once
// release is called, or after searchFor.
func (r *Runner) Search(ctx context.Context, user string) (line *websocket.Conn, release func(), err error) {
	var random [12]byte
	rand.Read(random[:])
	o := &one{name: "search-" + hex.EncodeToString(random[:]), asker: nameOf(user), users: map[*websocket.Conn]bool{}}
	for until := time.Now().Add(searchWait); !r.admit(o); {
		if time.Now().After(until) {
			return nil, nil, ErrSearching
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	o.turn.Lock()
	defer o.turn.Unlock()
	forget := func() { r.mu.Lock(); delete(r.people, o.name); r.mu.Unlock() }
	if line, err = r.start(ctx, o); err != nil {
		forget()
		return nil, nil, err
	}
	r.mu.Lock()
	o.users[line] = true
	r.mu.Unlock()
	var once sync.Once
	end := func() {
		once.Do(func() {
			line.CloseNow()
			o.turn.Lock()
			defer o.turn.Unlock()
			r.mu.Lock()
			up := o.up
			r.mu.Unlock()
			if up {
				r.stop(context.Background(), o)
			}
			forget()
		})
	}
	late := time.AfterFunc(searchFor, end)
	return line, func() { late.Stop(); end() }, nil
}

// Preview is like that, to show an app that's being worked on in space. All it can
// reach is what window connects it to. Everyone who asks for the same one gets a
// line to the same browser, and it goes soon after the last of them left.
func (r *Runner) Preview(ctx context.Context, user, space string, window func(ctx context.Context, network, address string) (net.Conn, error)) (line *websocket.Conn, release func(), err error) {
	name := "preview-" + nameOf(user+"\n"+space)
	r.mu.Lock()
	o := r.people[name]
	if o == nil {
		all, theirs := 0, 0
		for _, other := range r.people {
			if other.window != nil {
				all++
				if other.asker == nameOf(user) {
					theirs++
				}
			}
		}
		if all >= searchesAtOnce || theirs >= searchesEach {
			r.mu.Unlock()
			return nil, nil, ErrShowing
		}
		o = &one{name: name, asker: nameOf(user), users: map[*websocket.Conn]bool{}}
		r.people[name] = o
	}
	o.window = window
	r.mu.Unlock()
	if line, release, err = r.join(ctx, o, nil); err != nil {
		r.forget(o)
	}
	return line, release, err
}

// forget lets go of a preview that isn't running.
func (r *Runner) forget(o *one) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if o.window != nil && !o.up && r.people[o.name] == o {
		delete(r.people, o.name)
	}
}

// admit takes o in if there's room for another question.
func (r *Runner) admit(o *one) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	all, theirs := 0, 0
	for _, other := range r.people {
		if other.asker == "" || other.window != nil {
			continue
		}
		all++
		if other.asker == o.asker {
			theirs++
		}
	}
	if all >= searchesAtOnce || theirs >= searchesEach {
		return false
	}
	r.people[o.name] = o
	return true
}

// rest stops a browser that nobody came back to.
func (r *Runner) rest(o *one, era int) {
	o.turn.Lock()
	defer o.turn.Unlock()
	r.mu.Lock()
	wanted := o.era != era || len(o.users) > 0
	r.mu.Unlock()
	if !wanted {
		ctx, done := context.WithTimeout(context.Background(), time.Minute)
		defer done()
		r.stop(ctx, o)
		r.forget(o)
	}
}

// stop ends a browser and takes its network apart. o.turn is held.
func (r *Runner) stop(ctx context.Context, o *one) {
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer done()
	r.mu.Lock()
	id, door, shelf, lines := o.id, o.door, o.shelf, o.users
	delete(r.own, o.own)
	o.up, o.id, o.ip, o.own, o.door, o.shelf, o.users = false, "", "", "", nil, nil, map[*websocket.Conn]bool{}
	if o.timer != nil {
		o.timer.Stop()
	}
	r.mu.Unlock()
	if id != "" {
		// It hands its things back when it's told to end, and not when it's killed.
		if shelf != nil {
			select {
			case <-shelf.saved: // from an earlier one
			default:
			}
		}
		if o.asker == "" {
			r.docker.Stop(ctx, id, 30*time.Second)
		}
		if shelf != nil {
			select {
			case <-shelf.saved:
			case <-time.After(patience):
			}
		}
	}
	if shelf != nil {
		shelf.Close()
	}
	for line := range lines {
		line.CloseNow()
	}
	if door != nil {
		door.Close()
	}
	if id != "" {
		if err := r.docker.Remove(ctx, id); err != nil {
			log.Printf("Browser: couldn't remove one that stopped: %v", err)
		}
	}
	r.docker.DisconnectNetwork(ctx, o.container(), r.self())
	if err := r.docker.RemoveNetwork(ctx, o.container()); err != nil {
		log.Printf("Browser: couldn't remove a network: %v", err)
	}
}

// start brings a person's browser up. o.turn is held.
func (r *Runner) start(ctx context.Context, o *one) (_ *websocket.Conn, err error) {
	self := r.self()
	if self == "" {
		return nil, errors.New("Honeycomb has to run in Docker for this")
	}
	r.mu.Lock()
	running := 0
	for _, other := range r.people {
		if other.up && other.asker == "" {
			running++
		}
	}
	if o.asker == "" && running >= AtOnce {
		r.mu.Unlock()
		// One that's only waiting for its person to come back makes room.
		if !r.makeRoom(ctx) {
			return nil, ErrBusy
		}
		r.mu.Lock()
	}
	o.up = true
	bare := r.bare
	r.mu.Unlock()
	defer func() {
		if err != nil {
			r.stop(ctx, o)
		}
	}()
	set := func(change func()) { r.mu.Lock(); change(); r.mu.Unlock() }

	// Left from a start that was cut short.
	r.docker.Remove(ctx, o.container())
	r.docker.DisconnectNetwork(ctx, o.container(), self)
	r.docker.RemoveNetwork(ctx, o.container())
	if err := r.docker.CreateClosedNetwork(ctx, o.container(), labels()); err != nil {
		return nil, fmt.Errorf("couldn't make the browser's network: %w", err)
	}
	if err := r.docker.ConnectNetwork(ctx, o.container(), self); err != nil {
		return nil, fmt.Errorf("couldn't join the browser's network: %w", err)
	}
	me, err := r.docker.Inspect(ctx, self)
	if err != nil {
		return nil, err
	}
	own := me.NetworkSettings.Networks[o.container()].IPAddress
	if own == "" {
		return nil, errors.New("Honeycomb has no address on the browser's network")
	}
	// Before the browser is there, so it never finds the admin pages open.
	set(func() { o.own = own; r.own[own] = true })
	door, err := net.Listen("tcp", net.JoinHostPort(own, gatePort))
	if err != nil {
		return nil, err
	}
	set(func() { o.door = door })
	go gate.New(func(ctx context.Context, network, address string) (net.Conn, error) {
		r.mu.Lock()
		out := r.out
		if o.window != nil {
			out = o.window
		}
		r.mu.Unlock()
		return out(ctx, network, address)
	}).Serve(door)
	if o.asker == "" {
		if err := os.MkdirAll(r.local, 0o700); err != nil {
			return nil, fmt.Errorf("couldn't make the folder for what browsers keep: %w", err)
		}
		shelf, err := r.openShelf(o, own)
		if err != nil {
			return nil, err
		}
		set(func() { o.shelf = shelf })
	}

	line, err := r.launch(ctx, o, bare)
	if err != nil && !bare && ctx.Err() == nil && !errors.Is(err, docker.ErrNotFound) {
		// Some servers don't allow the kind of namespace Chromium's sandbox needs.
		r.docker.Remove(ctx, o.container())
		if line, err = r.launch(ctx, o, true); err == nil {
			set(func() { r.bare = true })
			log.Print("Browser: Chromium's own sandbox doesn't work on this server, so only the container keeps websites in")
		}
	}
	if errors.Is(err, docker.ErrNotFound) {
		return nil, BadRequest("this server is still downloading its browser. Try again in a few minutes")
	}
	return line, err
}

// makeRoom stops a browser that's open but not in use.
func (r *Runner) makeRoom(ctx context.Context) bool {
	r.mu.Lock()
	all := []*one{}
	for _, o := range r.people {
		if o.asker == "" && o.id != "" && len(o.users) == 0 {
			all = append(all, o)
		}
	}
	r.mu.Unlock()
	for _, o := range all {
		if !o.turn.TryLock() {
			continue
		}
		r.mu.Lock()
		free := o.id != "" && len(o.users) == 0
		r.mu.Unlock()
		if free {
			r.stop(ctx, o)
		}
		o.turn.Unlock()
		if free {
			return true
		}
	}
	return false
}

func (r *Runner) launch(ctx context.Context, o *one, bare bool) (*websocket.Conn, error) {
	id, err := r.docker.Create(ctx, r.spec(o, bare))
	if err != nil {
		return nil, err
	}
	if err := r.docker.Start(ctx, id); err != nil {
		r.docker.Remove(ctx, id)
		return nil, err
	}
	info, err := r.docker.Inspect(ctx, id)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	o.id, o.ip = id, info.NetworkSettings.Networks[o.container()].IPAddress
	r.mu.Unlock()
	for until := time.Now().Add(30 * time.Second); ; {
		line, err := r.dial(ctx, o)
		if err == nil {
			return line, nil
		}
		if info, gone := r.docker.Inspect(ctx, id); gone != nil || !info.State.Running {
			return nil, errors.New("the browser stopped as soon as it started")
		}
		if ctx.Err() != nil || time.Now().After(until) {
			return nil, fmt.Errorf("the browser didn't start: %w", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

//go:embed seccomp.json
var seccompDefault []byte

// seccomp is Docker's own list of what a container may do (seccomp.json, from
// github.com/moby/profiles, under the Apache licence), with what Chromium needs
// to put each website in a sandbox of its own.
var seccomp = sync.OnceValue(func() string {
	var list map[string]any
	if err := json.Unmarshal(seccompDefault, &list); err != nil {
		panic(err)
	}
	list["syscalls"] = append(list["syscalls"].([]any), map[string]any{"names": []string{"clone", "clone3", "unshare", "setns", "chroot"}, "action": "SCMP_ACT_ALLOW"})
	out, _ := json.Marshal(list)
	return string(out)
})

func (r *Runner) spec(o *one, bare bool) docker.ContainerSpec {
	flags := []string{
		"--remote-debugging-port=9223", "--user-data-dir=/profile", "--window-size=1280,800", "--lang=en-AU",
		"--proxy-server=http://" + o.own + ":" + gatePort,
		// Without this it would go to its own addresses directly, and so to the port that drives it.
		"--proxy-bypass-list=<-loopback>",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--disk-cache-dir=/tmp/cache", "--disk-cache-size=104857600", "--disable-background-networking", "--disable-component-update", "--mute-audio",
		"--use-angle=swiftshader", "--password-store=basic",
	}
	security := seccomp()
	if bare {
		flags, security = append(flags, "--no-sandbox"), ""
	}
	script, kept, room := begin, MaxKept, int64(memory)
	if o.asker != "" {
		script, kept, room = beginEmpty, 256<<20, searchMemory
	}
	return docker.ContainerSpec{
		Name:   o.container(),
		Image:  Image(),
		Labels: labels(),
		User:   fmt.Sprintf("%d:%d", uid, uid),
		Env:    []string{"HOME=/tmp"},
		// It only answers on its own loopback address, so socat opens it to this
		// network, which only Honeycomb is on. A lock left behind would stop it.
		Entrypoint: []string{"sh", "-c", script, net.JoinHostPort(o.own, shelfPort)},
		Cmd:        append(flags, "about:blank"),
		Network:    o.container(),
		Restart:    "no",
		Limits: &docker.Limits{
			ReadOnly: true,
			Tmpfs: map[string]string{
				"/tmp": "rw,nosuid,nodev,noexec,size=256m,mode=1777", "/dev/shm": "rw,nosuid,nodev,noexec,size=512m,mode=1777",
				"/profile": fmt.Sprintf("rw,nosuid,nodev,noexec,size=%dm,mode=0700,uid=%d,gid=%d", kept>>20, uid, uid),
			},
			Memory: room, CPUs: 2, Pids: 512, LogMB: 1, Seccomp: security,
		},
	}
}

func size(dir string) (total int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// client talks to browsers directly, whatever proxy is set for the rest.
var client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (r *Runner) dial(ctx context.Context, o *one) (*websocket.Conn, error) {
	r.mu.Lock()
	at := net.JoinHostPort(o.ip, port)
	r.mu.Unlock()
	ctx, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+at+"/json/version", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var about struct {
		Address string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&about); err != nil {
		return nil, err
	}
	// Only the path is taken from what the container says.
	_, path, ok := strings.Cut(about.Address, "/devtools/")
	if !ok {
		return nil, errors.New("the browser gave no address")
	}
	line, _, err := websocket.Dial(ctx, "ws://"+at+"/devtools/"+path, &websocket.DialOptions{HTTPClient: &http.Client{Transport: client.Transport}})
	if err != nil {
		return nil, err
	}
	line.SetReadLimit(maxMessage)
	return line, nil
}

// Guard turns away visitors to Honeycomb's own pages who come over a browser's
// network, so that not even a website that got out of Chromium can try them.
func (r *Runner) Guard(ln net.Listener) net.Listener { return &guard{ln, r} }

type guard struct {
	net.Listener
	r *Runner
}

func (g *guard) Accept() (net.Conn, error) {
	for {
		conn, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if at, ok := conn.LocalAddr().(*net.TCPAddr); ok {
			g.r.mu.Lock()
			closed := g.r.own[at.IP.String()]
			g.r.mu.Unlock()
			if closed {
				conn.Close()
				continue
			}
		}
		return conn, nil
	}
}

// Test opens a page in a browser made for this, and tries to reach what it
// shouldn't: this server, and the network it's on. It says what went wrong.
func (r *Runner) Test(ctx context.Context) error {
	const nobody = "" // no person has this name
	defer r.Forget(context.WithoutCancel(ctx), nobody)
	line, release, err := r.Connect(ctx, nobody, nil)
	if err != nil {
		return err
	}
	defer release()
	n := 0
	call := func(session, method string, params any, out any) error {
		n++
		data, _ := json.Marshal(map[string]any{"id": n, "method": method, "params": params, "sessionId": session})
		if session == "" {
			data, _ = json.Marshal(map[string]any{"id": n, "method": method, "params": params})
		}
		if err := line.Write(ctx, websocket.MessageText, data); err != nil {
			return err
		}
		for {
			_, data, err := line.Read(ctx)
			if err != nil {
				return err
			}
			var said struct {
				ID     int
				Result json.RawMessage
				Error  *struct{ Message string }
			}
			if json.Unmarshal(data, &said) != nil || said.ID != n {
				continue
			}
			if said.Error != nil {
				return errors.New(said.Error.Message)
			}
			if out == nil {
				return nil
			}
			return json.Unmarshal(said.Result, out)
		}
	}
	var tab struct{ TargetID, SessionID string }
	if err := call("", "Target.createTarget", map[string]any{"url": "about:blank"}, &tab); err != nil {
		return err
	}
	if err := call("", "Target.attachToTarget", map[string]any{"targetId": tab.TargetID, "flatten": true}, &tab); err != nil {
		return err
	}
	// What opens says so, by not being one of Chromium's own pages about errors or the gate's refusal.
	opens := func(address string) (string, error) {
		var went struct{ ErrorText string }
		if err := call(tab.SessionID, "Page.navigate", map[string]any{"url": address}, &went); err != nil {
			return "", err
		}
		if went.ErrorText != "" {
			return "", nil
		}
		time.Sleep(time.Second)
		var page struct {
			Result struct{ Value string }
		}
		err := call(tab.SessionID, "Runtime.evaluate", map[string]any{"expression": "document.title || document.body.innerText.slice(0, 200)", "returnByValue": true}, &page)
		return page.Result.Value, err
	}
	title, err := opens("https://example.com/")
	if err != nil {
		return err
	}
	if !strings.Contains(title, "Example") {
		return fmt.Errorf("it started, but couldn't open example.com (%q)", title)
	}
	r.mu.Lock()
	own := r.people[nameOf(nobody)].own
	r.mu.Unlock()
	for _, address := range []string{"http://" + own + ":8080/", "http://172.17.0.1/", "http://172.17.0.1:8080/", "http://localhost:9223/json/version", "http://127.0.0.1:8080/"} {
		said, err := opens(address)
		if err != nil {
			return err
		}
		if said != "" && !strings.Contains(said, "public internet") {
			return fmt.Errorf("it could reach %s, which it shouldn't", address)
		}
	}
	return nil
}
