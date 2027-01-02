// Package sandbox runs code that a model wrote, for people's AI apps. Each run
// gets a container of its own with no network, no rights and nothing of the
// server's in it, and the container is gone afterwards. Work that takes several
// runs, like changing a document and looking at the result, can keep its folder
// for a while. A run can be allowed to reach some sites on the internet;
// internet.go has how. What only works on Windows runs in a throwaway virtual
// machine; windows.go has that.
package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/box"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/settings"
)

// What the image is built from. Its tag comes from these files, so this
// Honeycomb always finds the image that belongs to it, and one that didn't change
// isn't downloaded again.
//
//go:embed image
var source embed.FS

// Repo is where CI puts the image: beside Honeycomb's own, since a package of
// its own would start out private.
const Repo = "ghcr.io/errordlien/honeycomb"

// Image is the image runs use. HONEYCOMB_SANDBOX_IMAGE is for trying another.
var Image = sync.OnceValue(func() string {
	if v := os.Getenv("HONEYCOMB_SANDBOX_IMAGE"); v != "" {
		return v
	}
	sum := sha256.New()
	fs.WalkDir(source, "image", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := source.ReadFile(path)
			fmt.Fprintf(sum, "%s %d\n", path, len(data))
			sum.Write(data)
		}
		return err
	})
	return Repo + ":sandbox-" + hex.EncodeToString(sum.Sum(nil))[:12]
})

const (
	// MaxFiles and MaxFileBytes are for the files sent with a run, together.
	MaxFiles     = 20
	MaxFileBytes = 24 << 20
	MaxCode      = 1 << 20
	// MaxSeconds is the longest a run may take.
	MaxSeconds     = 300
	defaultSeconds = 60

	// LibreOffice needs a few hundred MB, beside the files.
	memory   = 2 << 30
	workMB   = 512
	cpus     = 2
	pids     = 128
	maxReply = 96 << 20 // files, pictures and a folder as base64, and room for the rest

	// atOnce runs for everyone, perPerson for each. Others wait.
	atOnce    = 3
	perPerson = 2
	patience  = time.Minute

	label = "net.hive.honeycomb.sandbox"
)

// ErrBusy is for when a run waited too long for its turn.
var ErrBusy = errors.New("the sandbox is busy with other code. Try again in a minute")

// errDownloading is for before the image is there.
const errDownloading = BadRequest("this server is still downloading its sandbox. Try again in a few minutes")

// BadRequest is a run that can't be done as asked.
type BadRequest string

func (b BadRequest) Error() string { return string(b) }

// File is a file to work on, or one that the code made.
type File struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// Job is some code to run.
type Job struct {
	Language string `json:"language"` // python, javascript, bash or powershell
	Code     string `json:"code"`
	Files    []File `json:"files"`
	Seconds  int    `json:"seconds"` // 60 if left out, or 300 with sites
	// System is windows for the Windows sandbox, or windows-domain for the one
	// with a test domain. Those only take powershell. Anything else is Linux.
	System string `json:"system"`
	// Sites are the ones on the internet it may reach, by name. Without any it
	// has no network.
	Sites []string `json:"sites"`
	// Session is a name the app makes up. Runs with the same one, for the same
	// person, go on in the folder the last one left, and give back only what's
	// in outputs.
	Session string `json:"session"`
	// Look names pictures in the folder that the model wants to see afterwards.
	Look []string `json:"look"`
}

// Result is what came of it.
type Result struct {
	ExitCode int     `json:"exitCode"`
	TimedOut bool    `json:"timedOut"`
	Seconds  float64 `json:"seconds"`
	// Output is what it printed, errors included, with the middle left out if
	// there was a lot.
	Output string `json:"output"`
	// Files are the ones it made or changed. LeftOut names those that were too
	// many or too big.
	Files   []File   `json:"files"`
	LeftOut []string `json:"leftOut"`
	// Looks are the pictures the job asked for, and NotShown the names of those
	// that weren't there or were too much.
	Looks    []File   `json:"looks,omitempty"`
	NotShown []string `json:"notShown,omitempty"`
	// Fresh says a session's folder was empty at the start, and Kept that it's
	// there for the next run.
	Fresh bool `json:"fresh,omitempty"`
	Kept  bool `json:"kept,omitempty"`
	// Already names files sent again that were left as they are in the folder,
	// where they've been worked on. Taking one out there first gets it afresh.
	Already []string `json:"already,omitempty"`
	// Refused are the sites it tried that it wasn't allowed.
	Refused []string `json:"refused,omitempty"`
}

// answer is a Result with what only this server needs.
type answer struct {
	Result
	Folder []byte `json:"folder"`
	// Problem is why Windows couldn't take the job.
	Problem string `json:"problem"`
}

// Docker is what it needs of the Docker client.
type Docker interface {
	Create(ctx context.Context, spec docker.ContainerSpec) (string, error)
	Start(ctx context.Context, id string) error
	Wait(ctx context.Context, id string) (int, error)
	Remove(ctx context.Context, id string) error
	Output(ctx context.Context, id string, limit int64) ([]byte, error)
	Converse(ctx context.Context, id string, input []byte, limit int64) (func() ([]byte, error), error)
	Attach(ctx context.Context, id string) (io.ReadWriteCloser, error)
	List(ctx context.Context) ([]docker.ContainerSummary, error)
	Inspect(ctx context.Context, id string) (*docker.ContainerInfo, error)
	CreateClosedNetwork(ctx context.Context, name string, labels map[string]string) error
	ConnectNetwork(ctx context.Context, network, container string, aliases ...string) error
	RemoveNetwork(ctx context.Context, name string) error
	Networks(ctx context.Context, label string) ([]string, error)
}

// Runner runs code.
type Runner struct {
	docker Docker
	// local and host are the folder for files on their way in, as seen here and
	// by Docker.
	local, host string

	slots  chan struct{}
	online chan struct{}
	mu     sync.Mutex
	mine   map[string]chan struct{}
	// plain is set once Docker turned out not to have gVisor.
	plain bool
	// spaces are the workspaces there are, by spaceKey.
	spaces map[string]*Workspace

	folders folders
	windows windows
}

// New keeps files on their way in below local, which Docker knows as host.
func New(d Docker, local, host string) *Runner {
	return &Runner{docker: d, local: local, host: host, slots: make(chan struct{}, atOnce), online: make(chan struct{}, onlineAtOnce), mine: map[string]chan struct{}{}, spaces: map[string]*Workspace{}, folders: folders{dir: filepath.Join(local, "kept"), key: box.NewKey()}, windows: windows{turn: make(chan struct{}, 1)}}
}

// Clean removes what's left from before Honeycomb last stopped.
func (r *Runner) Clean(ctx context.Context) {
	r.folders.clear()
	r.dropSpare()
	os.RemoveAll(r.local)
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
		r.docker.RemoveNetwork(ctx, n)
	}
}

// Forget deletes the folders that were kept for more runs, the workspaces and the
// Windows that was waiting for the next one.
func (r *Runner) Forget() {
	r.StopAll(context.Background())
	r.folders.clear()
	r.dropSpare()
}

var (
	nameRe    = regexp.MustCompile(`^[^/\\\x00-\x1f]{1,150}$`)
	sessionRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
)

// OnWindows is whether it runs in the Windows sandbox, with a domain or without.
func (j *Job) OnWindows() bool { return j.System == Windows || j.System == WindowsDomain }

func (j *Job) check() error {
	switch j.Language {
	case "python", "javascript", "bash", "powershell":
	default:
		return BadRequest("the language has to be python, javascript, bash or powershell")
	}
	switch {
	case j.System != "" && j.System != "linux" && !j.OnWindows():
		return BadRequest("the system has to be linux, windows or windows-domain")
	case j.OnWindows() && j.Language != "powershell":
		return BadRequest("the Windows sandbox only runs powershell")
	}
	if strings.TrimSpace(j.Code) == "" {
		return BadRequest("there's no code to run")
	}
	if len(j.Code) > MaxCode {
		return BadRequest("the code is over 1 MB")
	}
	if err := j.checkSites(); err != nil {
		return err
	}
	usual, most := defaultSeconds, MaxSeconds
	if len(j.Sites) > 0 {
		usual, most = defaultSecondsOnline, MaxSecondsOnline
	}
	if j.OnWindows() {
		most = MaxSecondsOnline // much there is slow
	}
	if j.Seconds <= 0 {
		j.Seconds = usual
	}
	j.Seconds = min(j.Seconds, most)
	if len(j.Files) > MaxFiles {
		return BadRequest(fmt.Sprintf("that's more than %d files", MaxFiles))
	}
	if j.Session != "" && !sessionRe.MatchString(j.Session) {
		return BadRequest("a session is 16 to 64 letters and digits")
	}
	if len(j.Look) > MaxFiles {
		return BadRequest(fmt.Sprintf("that's more than %d pictures to look at", MaxFiles))
	}
	total, seen := 0, map[string]bool{}
	for _, f := range j.Files {
		if !nameRe.MatchString(f.Name) || strings.HasPrefix(f.Name, ".") || len(f.Name) > 240 {
			return BadRequest(fmt.Sprintf("%q can't be a file's name here", f.Name))
		}
		if seen[f.Name] {
			return BadRequest(fmt.Sprintf("there are two files called %q", f.Name))
		}
		seen[f.Name] = true
		total += len(f.Data)
	}
	if total > MaxFileBytes {
		return BadRequest(fmt.Sprintf("the files are over %d MB together", MaxFileBytes>>20))
	}
	return nil
}

// take waits for a place in a line, or gives up.
func take(ctx context.Context, line chan struct{}) error {
	select {
	case line <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ErrBusy
	}
}

// lineOf is where a person's own runs wait for each other.
func (r *Runner) lineOf(who string, most int) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mine[who] == nil {
		r.mine[who] = make(chan struct{}, most)
	}
	return r.mine[who]
}

// Run runs a job for a person and waits for it. started, if there is one, is
// called when the job is fine and its turn has come.
func (r *Runner) Run(ctx context.Context, user string, job Job, started func()) (*Result, error) {
	if err := job.check(); err != nil {
		return nil, err
	}
	mine := r.lineOf(user, perPerson)
	waiting, stop := context.WithTimeout(ctx, patience)
	defer stop()
	// Two runs in one folder would undo each other's work.
	var kept *folder
	if job.Session != "" {
		kept = r.folders.of(user, job.Session)
		defer r.folders.done(kept)
		if err := take(waiting, kept.turn); err != nil {
			return nil, err
		}
		defer func() { <-kept.turn }()
	}
	if err := take(waiting, mine); err != nil {
		return nil, err
	}
	defer func() { <-mine }()
	if job.OnWindows() {
		if err := take(waiting, r.windows.turn); err != nil {
			return nil, err
		}
		defer func() { <-r.windows.turn }()
	} else {
		if len(job.Sites) > 0 {
			// One each, so nobody takes them all.
			mine := r.lineOf(user+"\nonline", 1)
			if err := take(waiting, mine); err != nil {
				return nil, err
			}
			defer func() { <-mine }()
			if err := take(waiting, r.online); err != nil {
				return nil, err
			}
			defer func() { <-r.online }()
		}
		if err := take(waiting, r.slots); err != nil {
			return nil, err
		}
		defer func() { <-r.slots }()
	}
	if started != nil {
		started()
	}
	run := r.inLinux
	if job.OnWindows() {
		run = r.inWindows
	}
	res, err := run(ctx, job, kept)
	if err != nil {
		return nil, err
	}
	if kept != nil {
		if err := kept.save(res.Folder); err != nil {
			// What it made is still worth having.
			log.Printf("Sandbox: couldn't keep a folder: %v", err)
			kept.save(nil) // the one from before is out of date
			res.Kept = false
		}
	}
	return &res.Result, nil
}

// inLinux runs a job in a container of its own.
func (r *Runner) inLinux(ctx context.Context, job Job, kept *folder) (*answer, error) {
	name := settings.RandomString(16)
	input, err := bundle(job, kept)
	if err != nil {
		return nil, err
	}
	// The container stops the code by itself. This is for when it can't.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(job.Seconds)*time.Second+time.Minute)
	defer cancel()
	var way *gate
	if len(job.Sites) > 0 {
		var err error
		if way, err = r.openGate(ctx, name, job.Sites); err != nil {
			return nil, gateProblem(err)
		}
		defer r.closeGate(ctx, way)
	}
	id, output, err := r.start(ctx, name, way, input)
	if id != "" {
		defer func() {
			clean, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer done()
			if err := r.docker.Remove(clean, id); err != nil {
				log.Printf("Sandbox: couldn't remove a finished run: %v", err)
			}
		}()
	}
	if errors.Is(err, docker.ErrNotFound) {
		return nil, errDownloading
	}
	if err != nil {
		return nil, fmt.Errorf("the sandbox didn't start: %w", err)
	}
	out, err := output()
	if err != nil {
		return nil, fmt.Errorf("couldn't read what the sandbox made: %w", err)
	}
	var res answer
	if json.Unmarshal(out, &res) != nil {
		code, err := r.docker.Wait(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("the sandbox didn't finish: %w", err)
		}
		if code == 137 {
			return nil, BadRequest(fmt.Sprintf("the code used more than the %d MB of memory there is, which its files count towards", room(way)>>20))
		}
		return nil, fmt.Errorf("the sandbox stopped without a result (exit code %d)", code)
	}
	res.Refused = nil // only the gate knows
	if way != nil {
		res.Refused = r.refused(ctx, way)
	}
	return &res, nil
}

func gateProblem(err error) error {
	if errors.Is(err, docker.ErrNotFound) {
		return errDownloading
	}
	return fmt.Errorf("the sandbox couldn't get to the internet: %w", err)
}

// result waits for a container to finish, and gives what it wrote and its exit code.
func (r *Runner) result(ctx context.Context, id string) ([]byte, int, error) {
	code, err := r.docker.Wait(ctx, id)
	// A socket proxy hangs up when nothing was said for a while, often ten minutes.
	for tries := 0; err != nil && ctx.Err() == nil && tries < 3; tries++ {
		code, err = r.docker.Wait(ctx, id)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("the sandbox didn't finish: %w", err)
	}
	out, err := r.docker.Output(ctx, id, maxReply)
	if err != nil {
		return nil, 0, fmt.Errorf("couldn't read what the sandbox made: %w", err)
	}
	return out, code, nil
}

// room is how much memory a run has.
func room(way *gate) int64 {
	if way != nil {
		return memoryOnline
	}
	return memory
}

// jobFiles are what a run finds: what it's to do, the code, the files and the
// folder from last time. gate is for Windows, which learns only then where the
// internet is.
func jobFiles(job Job, gate string, kept *folder) (map[string][]byte, error) {
	about := map[string]any{"language": job.Language, "seconds": job.Seconds, "keep": job.Session != "", "online": len(job.Sites) > 0, "look": append([]string{}, job.Look...)}
	if gate != "" {
		about["gate"] = gate
	}
	data, _ := json.Marshal(about)
	files := map[string][]byte{"job.json": data, "code": []byte(job.Code)}
	for _, f := range job.Files {
		files["files/"+f.Name] = f.Data
	}
	if kept != nil {
		folder, err := kept.read()
		if err != nil {
			return nil, fmt.Errorf("couldn't get the folder from last time: %w", err)
		}
		if folder != nil {
			files["folder.tgz"] = folder
		}
	}
	return files, nil
}

// bundle packs them for run.py to read, with the length first. That way they
// never touch the disk.
func bundle(job Job, kept *folder) ([]byte, error) {
	files, err := jobFiles(job, "", kept)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Write(make([]byte, 8))
	pack := tar.NewWriter(&out)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := pack.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			return nil, err
		}
		if _, err := pack.Write(files[name]); err != nil {
			return nil, err
		}
	}
	if err := pack.Close(); err != nil {
		return nil, err
	}
	binary.BigEndian.PutUint64(out.Bytes(), uint64(out.Len()-8))
	return out.Bytes(), nil
}

// write puts a job where Windows' container can read it, which has started long
// before. The code runs as a user this server doesn't have, so everyone may read
// it; the folder above is closed.
func write(dir string, job Job, gate string, kept *folder) error {
	files, err := jobFiles(job, gate, kept)
	if err != nil {
		return err
	}
	if err := writeFiles(dir, files); err != nil {
		return fmt.Errorf("couldn't write the code to disk: %w", err)
	}
	return nil
}

func writeFiles(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	for _, d := range []string{dir, filepath.Join(dir, "files")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o755); err != nil {
			return err
		}
	}
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
		if err := os.Chmod(path, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) spec(name, runtime string, way *gate) docker.ContainerSpec {
	disk, network, hosts, exec := workMB, docker.NoNetwork, []string(nil), "noexec"
	if way != nil {
		disk, network, hosts = workMBOnline, way.network, []string{"internet:" + way.ip}
		// Terraform's providers are programs, and so is much of what pip gets.
		exec = "exec"
	}
	return docker.ContainerSpec{
		Name:    "honeycomb-run-" + name,
		Image:   Image(),
		Labels:  map[string]string{docker.ManagedLabel: "true", label: "true"},
		Network: network,
		// The only name it needs. Docker finds no others on a closed network.
		ExtraHosts: hosts,
		Restart:    "no",
		Talks:      true,
		Limits: &docker.Limits{
			ReadOnly: true,
			Tmpfs: map[string]string{
				"/work": fmt.Sprintf("rw,nosuid,nodev,%s,size=%dm,mode=1777", exec, disk),
				// For what it's given, which is all in memory.
				"/in": "rw,nosuid,nodev,noexec,size=64m,mode=1777",
			},
			Memory: room(way), CPUs: cpus, Pids: pids,
			Runtime: runtime,
		},
	}
}

// start prefers gVisor, which keeps the code away from the server's own kernel.
// Most servers don't have it, and then Docker's own isolation has to do.
func (r *Runner) start(ctx context.Context, name string, way *gate, input []byte) (string, func() ([]byte, error), error) {
	r.mu.Lock()
	plain := r.plain
	r.mu.Unlock()
	if !plain {
		id, err := r.docker.Create(ctx, r.spec(name, "runsc", way))
		if err == nil {
			var output func() ([]byte, error)
			if output, err = r.docker.Converse(ctx, id, input, maxReply); err == nil {
				return id, output, nil
			}
			r.docker.Remove(ctx, id)
		}
		if ctx.Err() != nil {
			return "", nil, err
		}
	}
	id, err := r.docker.Create(ctx, r.spec(name, "", way))
	if err != nil {
		return "", nil, err
	}
	output, err := r.docker.Converse(ctx, id, input, maxReply)
	if err != nil {
		return id, nil, err
	}
	if !plain {
		r.mu.Lock()
		r.plain = true
		r.mu.Unlock()
		log.Print("Sandbox: Docker has no gVisor (runsc), so code runs with Docker's own isolation")
	}
	return id, output, nil
}

// Strong reports whether runs are using gVisor, as far as is known.
func (r *Runner) Strong() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.plain
}
