package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/errordlien/honeycomb/internal/docker"
)

// fake is a Docker without gVisor whose containers answer at once.
type fake struct {
	mu      sync.Mutex
	specs   []docker.ContainerSpec
	seen    string // the job a container found
	reply   string
	code    int
	removed []string
	hold    chan struct{}
}

func (f *fake) Create(_ context.Context, s docker.ContainerSpec) (string, error) {
	if s.Limits.Runtime != "" {
		return "", errors.New("unknown or invalid runtime name: runsc")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs = append(f.specs, s)
	dir, _, _ := strings.Cut(s.Binds[0], ":")
	job, _ := os.ReadFile(filepath.Join(dir, "job.json"))
	code, _ := os.ReadFile(filepath.Join(dir, "code"))
	file, _ := os.ReadFile(filepath.Join(dir, "files", "a.csv"))
	f.seen = string(job) + string(code) + string(file)
	return s.Name, nil
}
func (f *fake) Start(context.Context, string) error { return nil }
func (f *fake) Wait(ctx context.Context, _ string) (int, error) {
	if f.hold != nil {
		<-f.hold
	}
	return f.code, nil
}
func (f *fake) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, id)
	return nil
}
func (f *fake) Output(context.Context, string, int64) ([]byte, error) { return []byte(f.reply), nil }
func (f *fake) List(context.Context) ([]docker.ContainerSummary, error) {
	mine := map[string]string{docker.ManagedLabel: "true", label: "true"}
	return []docker.ContainerSummary{{ID: "old", Labels: mine}, {ID: "synapse", Labels: map[string]string{docker.ManagedLabel: "true"}}}, nil
}

func TestRun(t *testing.T) {
	dir := t.TempDir()
	f := &fake{reply: `{"exitCode":0,"output":"hi","files":[{"name":"b.csv","data":"Yg=="}]}`}
	r := New(f, dir, dir)
	res, err := r.Run(t.Context(), "@a:x", Job{Language: "python", Code: "print()", Files: []File{{"a.csv", []byte("1,2")}}}, nil)
	if err != nil || res.Output != "hi" || string(res.Files[0].Data) != "b" {
		t.Fatal(res, err)
	}
	if f.seen != `{"language":"python","seconds":60}print()1,2` {
		t.Error("the container found", f.seen)
	}
	s := f.specs[0]
	if s.Network != "none" || !s.Limits.ReadOnly || s.Limits.Memory == 0 || s.Limits.Pids == 0 || len(s.Binds) != 1 || !strings.HasSuffix(s.Binds[0], ":ro") {
		t.Errorf("not closed off: %+v %+v", s, s.Limits)
	}
	if r.Strong() || len(f.removed) != 1 {
		t.Error("strong:", r.Strong(), "removed:", f.removed)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("left on disk:", left)
	}

	f.reply, f.code = "", 137
	if _, err := r.Run(t.Context(), "@a:x", Job{Language: "bash", Code: "x"}, nil); !errors.As(err, new(BadRequest)) || !strings.Contains(err.Error(), "memory") {
		t.Error(err)
	}
	r.Clean(t.Context())
	if !slices.Contains(f.removed, "old") || slices.Contains(f.removed, "synapse") {
		t.Error("cleaned up", f.removed)
	}
}

func TestRefuses(t *testing.T) {
	r := New(&fake{}, t.TempDir(), "")
	big := File{"a", make([]byte, MaxFileBytes+1)}
	for name, j := range map[string]Job{
		"language": {Language: "perl", Code: "x"},
		"nothing":  {Language: "bash", Code: " "},
		"path":     {Language: "bash", Code: "x", Files: []File{{Name: "../x"}}},
		"windows":  {Language: "bash", Code: "x", Files: []File{{Name: `a\b`}}},
		"hidden":   {Language: "bash", Code: "x", Files: []File{{Name: ".code.mjs"}}},
		"twice":    {Language: "bash", Code: "x", Files: []File{{Name: "a"}, {Name: "a"}}},
		"big":      {Language: "bash", Code: "x", Files: []File{big}},
	} {
		if _, err := r.Run(t.Context(), "", j, nil); !errors.As(err, new(BadRequest)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTakesTurns(t *testing.T) {
	f := &fake{reply: "{}", hold: make(chan struct{})}
	r := New(f, t.TempDir(), "")
	began := make(chan struct{}, 2)
	var running sync.WaitGroup
	for range perPerson {
		running.Go(func() {
			r.Run(context.Background(), "@a:x", Job{Language: "bash", Code: "x"}, func() { began <- struct{}{} })
		})
		<-began
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := r.Run(ctx, "@a:x", Job{Language: "bash", Code: "x"}, nil); !errors.Is(err, ErrBusy) {
		t.Error("a third at once:", err)
	}
	close(f.hold)
	running.Wait()
}

// TestReal runs the image itself: HONEYCOMB_SANDBOX_IMAGE=... go test ./internal/sandbox
func TestReal(t *testing.T) {
	if os.Getenv("HONEYCOMB_SANDBOX_IMAGE") == "" {
		t.Skip("no image to try")
	}
	d, err := docker.New()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r := New(d, dir, dir)
	run := func(language, code string, seconds int, files ...File) *Result {
		t.Helper()
		res, err := r.Run(t.Context(), "@a:x", Job{Language: language, Code: code, Seconds: seconds, Files: files}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	names := func(r *Result) string {
		var out []string
		for _, f := range r.Files {
			out = append(out, f.Name)
		}
		return strings.Join(out, " ")
	}
	csv := File{"a.csv", []byte("x,y\n1,2\n3,5\n")}

	t.Run("data", func(t *testing.T) {
		t.Parallel()
		res := run("python", "import pandas as pd, matplotlib.pyplot as plt\ndf = pd.read_csv('a.csv')\ndf.plot(); plt.show()\ndf.to_excel('out.xlsx')\ndf.y.sum()", 0, csv)
		if res.Output != "7\n" || names(res) != "chart-1.png out.xlsx" {
			t.Errorf("%q %s", res.Output, names(res))
		}
	})
	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		res := run("python", "x = 1\nraise ValueError('no')", 0)
		if res.ExitCode != 1 || !strings.Contains(res.Output, `File "code.py", line 2`) || strings.Contains(res.Output, "cell.py") {
			t.Errorf("%+v", res)
		}
	})
	t.Run("javascript", func(t *testing.T) {
		t.Parallel()
		if res := run("javascript", "import fs from 'fs'; fs.appendFileSync('a.csv', '4,4'); console.log(1+1)", 0, csv); res.Output != "2\n" || names(res) != "a.csv" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("late", func(t *testing.T) {
		t.Parallel()
		if res := run("bash", "echo hi; (while true; do date > left; sleep 0.1; done) & sleep 100", 2); !res.TimedOut || res.Output != "hi\n" || names(res) != "left" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("a great deal", func(t *testing.T) {
		t.Parallel()
		res := run("python", "print('x' * 10_000_000)\nopen('big','wb').write(bytes(25_000_000))\nopen('ok','wb').write(__import__('os').urandom(19_000_000))\nNone", 0)
		if len(res.Output) > 101_000 || !strings.Contains(res.Output, "left out") || names(res) != "ok" || len(res.LeftOut) != 1 || len(res.Files[0].Data) != 19_000_000 {
			t.Error(len(res.Output), names(res), res.LeftOut)
		}
	})
	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		res, err := r.Run(t.Context(), "@b:x", Job{Language: "python", Code: "x = []\nwhile True: x.append(bytearray(50_000_000))"}, nil)
		if err == nil && !strings.Contains(res.Output, "memory") {
			t.Errorf("%+v", res)
		}
		if err != nil && !errors.As(err, new(BadRequest)) {
			t.Error(err)
		}
	})
	t.Run("ways out", func(t *testing.T) {
		t.Parallel()
		res := run("bash", `id -u
grep -E 'CapEff|NoNewPrivs|Seccomp:' /proc/self/status | awk '{print $2}' | xargs
ls /sys/class/net
touch /opt/x /in/x 2>/dev/null && echo wrote
ls /var/run/docker.sock /data 2>/dev/null
kill -9 1; kill -STOP 1
ln -s /etc/passwd link; mkfifo pipe
for i in $(seq 1 135); do sleep 60 & done 2>/dev/null
echo still here`, 20)
		if !strings.HasPrefix(res.Output, "10001\n0000000000000000 1 2\nlo\n") || strings.Contains(res.Output, "wrote") || strings.Contains(res.Output, "docker.sock") || strings.Contains(res.Output, "/data") || names(res) != "" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("made-up answers", func(t *testing.T) {
		t.Parallel()
		// It can write where the answer goes. That only spoils its own.
		res, err := r.Run(t.Context(), "@c:x", Job{Language: "bash", Code: `head -c 1000 /dev/zero > /proc/1/fd/1 || echo no`}, nil)
		b, _ := json.Marshal(res)
		t.Log(string(b), err)
	})
}
