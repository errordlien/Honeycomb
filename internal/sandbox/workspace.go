package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	out "github.com/errordlien/honeycomb/internal/gate"
	"github.com/errordlien/honeycomb/internal/pipe"
)

// A workspace is a container that stays between commands, for a chat that works
// on code: what was installed is still there, a program can keep running, and its
// ports can be reached from here. It has no network at all. Everything goes
// through its standard input and output (internal/pipe, image/workspace.py), and
// so does its way to the internet, which ends here at a gate that only lets
// through the sites that a command running at the time was allowed.

const (
	// Workspaces for each person, and for everyone. One that nobody uses makes room.
	spacesEach = 3
	spacesAll  = 6
	// spaceFor is how long one waits for the next command.
	spaceFor = time.Hour
	// MaxPut is the biggest file that can be put in or taken out.
	MaxPut = 128 << 20
	// MaxSecondsSpace is the longest a command may take, unless it's one that's
	// meant to go on.
	MaxSecondsSpace = 1800
	runsEach        = 8

	spaceCPUs = 4
	spacePids = 1024
)

// ErrNoWorkspace is for one that isn't there, or not any more.
var ErrNoWorkspace = errors.New("that workspace has stopped")

// ErrFull is for when others have them all.
const ErrFull = BadRequest("other people are using all the workspaces this server runs at once. Try again in a few minutes")

// Workspace is one of them.
type Workspace struct {
	runner *Runner
	key    string
	user   string
	turn   sync.Mutex // held while it starts or stops

	mu   sync.Mutex
	id   string
	pipe *pipe.Pipe
	// stop ends the connection to it.
	stop context.CancelFunc
	// sites are the ones commands may reach now, by how many of those there are.
	sites map[string]int
	tried []string
	runs  int
	last  time.Time
	timer *time.Timer
}

// Command is something to run in a workspace.
type Command struct {
	Command string            `json:"command"`
	Folder  string            `json:"folder"`
	Env     map[string]string `json:"env"`
	Seconds int               `json:"seconds"` // none is for one that goes on until it's stopped
	Sites   []string          `json:"sites"`
}

// Ended is how it went.
type Ended struct {
	Exit   int    `json:"exit"`
	Late   bool   `json:"late"`
	Folder string `json:"folder"` // where it was when it ended
	// Refused are the sites that something tried in the meantime that weren't allowed.
	Refused []string `json:"refused,omitempty"`
}

var envRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)

func (c *Command) check() error {
	switch {
	case strings.TrimSpace(c.Command) == "":
		return BadRequest("there's no command to run")
	case len(c.Command) > 32<<10:
		return BadRequest("the command is over 32 KB")
	case strings.ContainsRune(c.Command, 0) || strings.ContainsRune(c.Folder, 0):
		return BadRequest("there's a zero byte in the command")
	}
	size := 0
	for name, value := range c.Env {
		if size += len(name) + len(value); !envRe.MatchString(name) || strings.ContainsRune(value, 0) {
			return BadRequest(fmt.Sprintf("%q can't be set for a command", name))
		}
	}
	if size > 24<<10 || len(c.Env) > 100 {
		return BadRequest("that's more than can be set for a command")
	}
	c.Seconds = min(max(c.Seconds, 0), MaxSecondsSpace)
	job := Job{Sites: c.Sites}
	err := job.checkSites()
	c.Sites = job.Sites
	return err
}

func spaceKey(user, session string) string {
	sum := sha256.Sum256([]byte("workspace\x00" + user + "\x00" + session))
	return hex.EncodeToString(sum[:12])
}

// Open gives a person's workspace by the name their app made up, and starts it
// if it isn't there. fresh says that it did, so there's nothing in it.
func (r *Runner) Open(ctx context.Context, user, session string) (w *Workspace, fresh bool, err error) {
	if !sessionRe.MatchString(session) {
		return nil, false, BadRequest("a session is 16 to 64 letters and digits")
	}
	key := spaceKey(user, session)
	for {
		if err := r.makeRoom(ctx, user, key); err != nil {
			return nil, false, err
		}
		r.mu.Lock()
		if w = r.spaces[key]; w == nil {
			w = &Workspace{runner: r, key: key, user: user, sites: map[string]int{}, last: time.Now()}
			r.spaces[key] = w
		}
		r.mu.Unlock()
		w.turn.Lock()
		r.mu.Lock()
		still := r.spaces[key] == w
		r.mu.Unlock()
		if still {
			break
		}
		w.turn.Unlock() // it was stopped in the meantime
	}
	defer w.turn.Unlock()
	if w.up() {
		w.rest()
		return w, false, nil
	}
	w.end(ctx) // whatever is left of it
	if err := w.start(ctx); err != nil {
		w.end(ctx)
		r.mu.Lock()
		if r.spaces[key] == w {
			delete(r.spaces, key)
		}
		r.mu.Unlock()
		return nil, false, err
	}
	w.rest()
	return w, true, nil
}

// Find gives one that's running.
func (r *Runner) Find(user, session string) (*Workspace, error) {
	r.mu.Lock()
	w := r.spaces[spaceKey(user, session)]
	r.mu.Unlock()
	if w == nil || !w.up() {
		return nil, ErrNoWorkspace
	}
	return w, nil
}

// makeRoom stops the one that waited longest, if there are too many.
func (r *Runner) makeRoom(ctx context.Context, user, key string) error {
	for {
		r.mu.Lock()
		all := []*Workspace{}
		theirs := 0
		for _, w := range r.spaces {
			if w.key == key {
				r.mu.Unlock()
				return nil
			}
			all = append(all, w)
			if w.user == user {
				theirs++
			}
		}
		r.mu.Unlock()
		if theirs < spacesEach && len(all) < spacesAll {
			return nil
		}
		var oldest *Workspace
		var since time.Time
		for _, w := range all {
			w.mu.Lock()
			if w.runs == 0 && (theirs < spacesEach || w.user == user) && (oldest == nil || w.last.Before(since)) {
				oldest, since = w, w.last
			}
			w.mu.Unlock()
		}
		if oldest == nil {
			if theirs >= spacesEach {
				return BadRequest(fmt.Sprintf("something is still running in your %d other workspaces. Stop one first", theirs))
			}
			return ErrFull
		}
		oldest.Stop(ctx)
	}
}

func (w *Workspace) up() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pipe == nil {
		return false
	}
	select {
	case <-w.pipe.Done():
		return false
	default:
		return true
	}
}

// share is how much memory one may have: a part of the server's, as a small one
// couldn't spare as much.
var share = sync.OnceValue(func() int64 {
	total := int64(16 << 30)
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		var kb int64
		if _, err := fmt.Sscanf(string(data), "MemTotal: %d kB", &kb); err == nil && kb > 0 {
			total = kb << 10
		}
	}
	return min(max(total/6, 3<<30), 8<<30)
})

func (w *Workspace) spec(runtime string) docker.ContainerSpec {
	return docker.ContainerSpec{
		Name:       "honeycomb-workspace-" + w.key,
		Image:      Image(),
		Entrypoint: []string{"python", "-I", "/opt/workspace.py"},
		Labels:     labels(),
		Network:    docker.NoNetwork,
		Restart:    "no",
		Talks:      true,
		Limits: &docker.Limits{
			ReadOnly: true,
			// Programs that were installed or built have to start.
			Tmpfs:  map[string]string{"/work": fmt.Sprintf("rw,nosuid,nodev,exec,size=%dm,mode=1777", share()>>20*2/3)},
			Memory: share(), CPUs: spaceCPUs, Pids: spacePids,
			Runtime: runtime,
		},
	}
}

// start brings it up. turn is held.
func (w *Workspace) start(ctx context.Context) error {
	r := w.runner
	r.mu.Lock()
	plain := r.plain
	r.mu.Unlock()
	r.docker.Remove(ctx, w.spec("").Name)
	// It outlives the request that started it.
	living, stop := context.WithCancel(context.WithoutCancel(ctx))
	try := func(runtime string) (string, io.ReadWriteCloser, error) {
		id, err := r.docker.Create(ctx, w.spec(runtime))
		if err != nil {
			return "", nil, err
		}
		conn, err := r.docker.Attach(living, id)
		if err != nil {
			r.docker.Remove(context.WithoutCancel(ctx), id)
		}
		return id, conn, err
	}
	var id string
	var conn io.ReadWriteCloser
	err := errors.New("not tried yet")
	if !plain {
		id, conn, err = try("runsc")
	}
	if err != nil {
		id, conn, err = try("")
	}
	if err != nil {
		stop()
		if errors.Is(err, docker.ErrNotFound) {
			return errDownloading
		}
		return fmt.Errorf("the workspace didn't start: %w", err)
	}
	door := &door{come: make(chan net.Conn), over: make(chan struct{})}
	line := pipe.New(conn, func(_ json.RawMessage, s *pipe.Stream) { door.pass(s) })
	go func() {
		<-line.Done()
		door.Close()
	}()
	go out.New(w.reach).Serve(door)
	w.mu.Lock()
	w.id, w.pipe, w.stop = id, line, stop
	w.mu.Unlock()
	return nil
}

// door hands what the workspace sends out to the gate.
type door struct {
	come chan net.Conn
	over chan struct{}
	once sync.Once
}

func (d *door) pass(conn net.Conn) {
	select {
	case d.come <- conn:
	case <-d.over:
		conn.Close()
	}
}
func (d *door) Accept() (net.Conn, error) {
	select {
	case conn := <-d.come:
		return conn, nil
	case <-d.over:
		return nil, net.ErrClosed
	}
}
func (d *door) Close() error   { d.once.Do(func() { close(d.over) }); return nil }
func (d *door) Addr() net.Addr { return &net.TCPAddr{} }

// outside is how a workspace gets to a site. Only tests change it.
var outside = out.Outside.DialContext

// reach lets the workspace out to the sites that what's running may reach.
func (w *Workspace) reach(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	w.mu.Lock()
	fine := w.sites[host] > 0 && (port == "80" || port == "443")
	if !fine && len(w.tried) < 50 && len(address) < 260 {
		shown := host
		if port != "80" && port != "443" {
			shown = address
		}
		if !slices.Contains(w.tried, shown) {
			w.tried = append(w.tried, shown)
		}
	}
	w.mu.Unlock()
	if !fine {
		return nil, out.Refusal(fmt.Sprintf("This may not reach %s.", host))
	}
	return outside(ctx, network, net.JoinHostPort(host, port))
}

// begin counts something as using it.
func (w *Workspace) begin(sites []string) (*pipe.Pipe, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pipe == nil {
		return nil, ErrNoWorkspace
	}
	if w.runs >= runsEach {
		return nil, BadRequest(fmt.Sprintf("%d things are running in that workspace already", w.runs))
	}
	w.runs++
	w.last = time.Now()
	for _, s := range sites {
		w.sites[s]++
	}
	return w.pipe, nil
}

func (w *Workspace) done(sites []string) {
	w.mu.Lock()
	w.runs--
	w.last = time.Now()
	for _, s := range sites {
		if w.sites[s]--; w.sites[s] <= 0 {
			delete(w.sites, s)
		}
	}
	w.mu.Unlock()
	w.rest()
}

// rest starts the wait for the next use.
func (w *Workspace) rest() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.last = time.Now()
	if w.timer != nil {
		w.timer.Stop()
	}
	w.timer = time.AfterFunc(spaceFor, func() {
		w.mu.Lock()
		idle := w.runs == 0 && time.Since(w.last) >= spaceFor
		w.mu.Unlock()
		if idle {
			w.Stop(context.Background())
		}
	})
}

// Run runs a command, and writes what it says to into as it comes. It stops the
// command when ctx ends.
func (w *Workspace) Run(ctx context.Context, c Command, into io.Writer) (*Ended, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	line, err := w.begin(c.Sites)
	if err != nil {
		return nil, err
	}
	defer w.done(c.Sites)
	w.mu.Lock()
	before := len(w.tried)
	w.mu.Unlock()
	s, err := line.Open(map[string]any{"do": "run", "command": c.Command, "folder": c.Folder, "env": c.Env, "seconds": c.Seconds})
	if err != nil {
		return nil, ErrNoWorkspace
	}
	defer s.Close()
	defer context.AfterFunc(ctx, func() { s.Close() })()
	if _, err := io.Copy(into, s); err != nil {
		return nil, problem(ctx, err)
	}
	var ended Ended
	if err := s.Last(&ended); err != nil {
		return nil, fmt.Errorf("the workspace gave an odd answer: %w", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ended.Refused = []string{}
	for _, site := range w.tried[min(before, len(w.tried)):] {
		if w.sites[site] == 0 {
			ended.Refused = append(ended.Refused, site)
		}
	}
	if w.runs == 1 {
		w.tried = nil // or a site that's refused twice is only told of once
	}
	return &ended, nil
}

func problem(ctx context.Context, err error) error {
	var why pipe.Refused
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &why) && why != "":
		return BadRequest(why)
	case errors.Is(err, pipe.ErrClosed):
		return BadRequest("the workspace stopped. It may have used more memory than there is, which its files count towards")
	}
	return err
}

// Put writes a file, which is at path below /work.
func (w *Workspace) Put(ctx context.Context, path string, from io.Reader) error {
	line, err := w.begin(nil)
	if err != nil {
		return err
	}
	defer w.done(nil)
	s, err := line.Open(map[string]any{"do": "put", "path": path})
	if err != nil {
		return ErrNoWorkspace
	}
	defer s.Close()
	defer context.AfterFunc(ctx, func() { s.Close() })()
	if _, err := io.Copy(s, from); err != nil {
		return problem(ctx, err)
	}
	s.CloseWrite()
	if _, err := io.Copy(io.Discard, s); err != nil {
		return problem(ctx, err)
	}
	return nil
}

// Get reads a file.
func (w *Workspace) Get(ctx context.Context, path string, into io.Writer) error {
	line, err := w.begin(nil)
	if err != nil {
		return err
	}
	defer w.done(nil)
	s, err := line.Open(map[string]any{"do": "get", "path": path})
	if err != nil {
		return ErrNoWorkspace
	}
	defer s.Close()
	defer context.AfterFunc(ctx, func() { s.Close() })()
	n, err := io.Copy(into, io.LimitReader(s, MaxPut+1))
	if err != nil {
		return problem(ctx, err)
	}
	if n > MaxPut {
		return BadRequest(fmt.Sprintf("that file is over %d MB", MaxPut>>20))
	}
	return nil
}

// Dial connects to a program in the workspace.
func (w *Workspace) Dial(port string) (net.Conn, error) {
	w.mu.Lock()
	line := w.pipe
	w.mu.Unlock()
	if line == nil {
		return nil, ErrNoWorkspace
	}
	return line.Open(map[string]any{"do": "connect", "port": port})
}

// Window is how a browser that shows what runs in the workspace gets anywhere:
// to the workspace's own programs as localhost, and to the sites it's allowed.
func (w *Workspace) Window(sites []string) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		host = strings.TrimSuffix(strings.ToLower(host), ".")
		switch {
		case host == "localhost" || host == "127.0.0.1" || host == "0.0.0.0" || host == "::1":
			return w.Dial(port)
		case slices.Contains(sites, host):
			return outside(ctx, network, net.JoinHostPort(host, port))
		}
		return nil, out.Refusal(fmt.Sprintf("The preview may not reach %s.", host))
	}
}

// CheckSites tidies names of sites, or says what's wrong with one.
func CheckSites(sites []string) ([]string, error) {
	job := Job{Sites: sites}
	err := job.checkSites()
	return job.Sites, err
}

// Stop ends it. Everything in it is gone.
func (w *Workspace) Stop(ctx context.Context) {
	r := w.runner
	r.mu.Lock()
	if r.spaces[w.key] == w {
		delete(r.spaces, w.key)
	}
	r.mu.Unlock()
	w.turn.Lock()
	defer w.turn.Unlock()
	w.end(ctx)
}

// end takes it down. turn is held.
func (w *Workspace) end(ctx context.Context) {
	w.mu.Lock()
	id, line, stop := w.id, w.pipe, w.stop
	w.id, w.pipe, w.stop = "", nil, nil
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	if line != nil {
		line.Close()
		stop()
	}
	if id != "" {
		ctx, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer done()
		if err := w.runner.docker.Remove(ctx, id); err != nil {
			log.Printf("Sandbox: couldn't remove a workspace: %v", err)
		}
	}
}

// StopAll ends every workspace.
func (r *Runner) StopAll(ctx context.Context) {
	r.mu.Lock()
	all := []*Workspace{}
	for _, w := range r.spaces {
		all = append(all, w)
	}
	r.mu.Unlock()
	var busy sync.WaitGroup
	for _, w := range all {
		busy.Go(func() { w.Stop(ctx) })
	}
	busy.Wait()
}
