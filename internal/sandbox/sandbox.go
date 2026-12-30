// Package sandbox runs code that a model wrote, for people's AI apps. Each run
// gets a container of its own with no network, no rights and nothing of the
// server's in it, and the container is gone afterwards.
package sandbox

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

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

	memory   = 1 << 30
	workMB   = 512
	cpus     = 2
	pids     = 128
	maxReply = 48 << 20 // 30 MB of files as base64, and room for the rest

	// atOnce runs for everyone, perPerson for each. Others wait.
	atOnce    = 3
	perPerson = 2
	patience  = time.Minute

	label = "net.hive.honeycomb.sandbox"
)

// ErrBusy is for when a run waited too long for its turn.
var ErrBusy = errors.New("the sandbox is busy with other code. Try again in a minute")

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
	Language string `json:"language"` // python, javascript or bash
	Code     string `json:"code"`
	Files    []File `json:"files"`
	Seconds  int    `json:"seconds"` // 60 if left out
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
}

// Docker is what it needs of the Docker client.
type Docker interface {
	Create(ctx context.Context, spec docker.ContainerSpec) (string, error)
	Start(ctx context.Context, id string) error
	Wait(ctx context.Context, id string) (int, error)
	Remove(ctx context.Context, id string) error
	Output(ctx context.Context, id string, limit int64) ([]byte, error)
	List(ctx context.Context) ([]docker.ContainerSummary, error)
}

// Runner runs code.
type Runner struct {
	docker Docker
	// local and host are the folder for files on their way in, as seen here and
	// by Docker.
	local, host string

	slots chan struct{}
	mu    sync.Mutex
	mine  map[string]chan struct{}
	// plain is set once Docker turned out not to have gVisor.
	plain bool
}

// New keeps files on their way in below local, which Docker knows as host.
func New(d Docker, local, host string) *Runner {
	return &Runner{docker: d, local: local, host: host, slots: make(chan struct{}, atOnce), mine: map[string]chan struct{}{}}
}

// Clean removes what's left from before Honeycomb last stopped.
func (r *Runner) Clean(ctx context.Context) {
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
}

var nameRe = regexp.MustCompile(`^[^/\\\x00-\x1f]{1,150}$`)

func (j *Job) check() error {
	switch j.Language {
	case "python", "javascript", "bash":
	default:
		return BadRequest("the language has to be python, javascript or bash")
	}
	if strings.TrimSpace(j.Code) == "" {
		return BadRequest("there's no code to run")
	}
	if len(j.Code) > MaxCode {
		return BadRequest("the code is over 1 MB")
	}
	if j.Seconds <= 0 {
		j.Seconds = defaultSeconds
	}
	j.Seconds = min(j.Seconds, MaxSeconds)
	if len(j.Files) > MaxFiles {
		return BadRequest(fmt.Sprintf("that's more than %d files", MaxFiles))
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

// Run runs a job for a person and waits for it. started, if there is one, is
// called when the job is fine and its turn has come.
func (r *Runner) Run(ctx context.Context, user string, job Job, started func()) (*Result, error) {
	if err := job.check(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	mine := r.mine[user]
	if mine == nil {
		mine = make(chan struct{}, perPerson)
		r.mine[user] = mine
	}
	r.mu.Unlock()
	waiting, stop := context.WithTimeout(ctx, patience)
	defer stop()
	if err := take(waiting, mine); err != nil {
		return nil, err
	}
	defer func() { <-mine }()
	if err := take(waiting, r.slots); err != nil {
		return nil, err
	}
	defer func() { <-r.slots }()
	if started != nil {
		started()
	}

	name := settings.RandomString(16)
	dir := filepath.Join(r.local, name)
	defer os.RemoveAll(dir)
	if err := write(dir, job); err != nil {
		return nil, fmt.Errorf("couldn't write the code to disk: %w", err)
	}
	// The container stops the code by itself. This is for when it can't.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(job.Seconds)*time.Second+time.Minute)
	defer cancel()
	id, err := r.start(ctx, name)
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
		return nil, BadRequest("this server is still downloading its sandbox. Try again in a few minutes")
	}
	if err != nil {
		return nil, fmt.Errorf("the sandbox didn't start: %w", err)
	}
	code, err := r.docker.Wait(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("the sandbox didn't finish: %w", err)
	}
	out, err := r.docker.Output(ctx, id, maxReply)
	if err != nil {
		return nil, fmt.Errorf("couldn't read what the sandbox made: %w", err)
	}
	var res Result
	if json.Unmarshal(out, &res) != nil {
		if code == 137 {
			return nil, BadRequest(fmt.Sprintf("the code used more than the %d MB of memory there is, which its files count towards", memory>>20))
		}
		return nil, fmt.Errorf("the sandbox stopped without a result (exit code %d)", code)
	}
	return &res, nil
}

// write puts a job where the container can read it. The code runs as a user
// this server doesn't have, so everyone may read it; the folder above is closed.
func write(dir string, job Job) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	about, _ := json.Marshal(map[string]any{"language": job.Language, "seconds": job.Seconds})
	files := map[string][]byte{"job.json": about, "code": []byte(job.Code)}
	for _, f := range job.Files {
		files[filepath.Join("files", f.Name)] = f.Data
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

func (r *Runner) spec(name, runtime string) docker.ContainerSpec {
	return docker.ContainerSpec{
		Name:    "honeycomb-run-" + name,
		Image:   Image(),
		Labels:  map[string]string{docker.ManagedLabel: "true", label: "true"},
		Binds:   []string{filepath.Join(r.host, name) + ":/in:ro"},
		Network: docker.NoNetwork,
		Restart: "no",
		Limits: &docker.Limits{
			ReadOnly: true,
			Tmpfs:    map[string]string{"/work": fmt.Sprintf("rw,nosuid,nodev,size=%dm,mode=1777", workMB)},
			Memory:   memory, CPUs: cpus, Pids: pids,
			// Docker writes each piece as JSON, which takes a little more.
			LogMB:   (maxReply >> 20) * 5 / 4,
			Runtime: runtime,
		},
	}
}

// start prefers gVisor, which keeps the code away from the server's own kernel.
// Most servers don't have it, and then Docker's own isolation has to do.
func (r *Runner) start(ctx context.Context, name string) (string, error) {
	r.mu.Lock()
	plain := r.plain
	r.mu.Unlock()
	if !plain {
		id, err := r.docker.Create(ctx, r.spec(name, "runsc"))
		if err == nil {
			if err = r.docker.Start(ctx, id); err == nil {
				return id, nil
			}
			r.docker.Remove(ctx, id)
		}
		if ctx.Err() != nil {
			return "", err
		}
	}
	id, err := r.docker.Create(ctx, r.spec(name, ""))
	if err != nil {
		return "", err
	}
	if err := r.docker.Start(ctx, id); err != nil {
		return id, err
	}
	if !plain {
		r.mu.Lock()
		r.plain = true
		r.mu.Unlock()
		log.Print("Sandbox: Docker has no gVisor (runsc), so code runs with Docker's own isolation")
	}
	return id, nil
}

// Strong reports whether runs are using gVisor, as far as is known.
func (r *Runner) Strong() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.plain
}
