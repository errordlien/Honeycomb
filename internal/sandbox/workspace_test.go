package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/pipe"
)

const spaceName = "abcdefghijklmnop"

type both struct {
	io.Reader
	io.WriteCloser
	stop func()
}

func (b both) Close() error { b.stop(); return b.WriteCloser.Close() }

// here runs the workspace's own program on this computer, without a container.
func here(t *testing.T) *fake {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("there's no Python here")
	}
	f := &fake{}
	f.attach = func(ctx context.Context) (io.ReadWriteCloser, error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		ln.Close()
		c := exec.CommandContext(ctx, "python3", "-I", "image/workspace.py")
		c.Env = append(c.Environ(), "WORKSPACE="+t.TempDir(), "WORKSPACE_PROXY="+port)
		var errs bytes.Buffer
		c.Stderr = &errs
		in, _ := c.StdinPipe()
		out, _ := c.StdoutPipe()
		if err := c.Start(); err != nil {
			return nil, err
		}
		var once sync.Once
		stop := func() { once.Do(func() { c.Process.Kill(); c.Wait() }) }
		t.Cleanup(func() {
			stop()
			if errs.Len() > 0 {
				t.Log(errs.String())
			}
		})
		return both{out, in, stop}, nil
	}
	return f
}

func TestWorkspace(t *testing.T) {
	r := New(here(t), t.TempDir(), "")
	ctx := t.Context()
	w, fresh, err := r.Open(ctx, "@a:b", spaceName)
	if err != nil || !fresh {
		t.Fatal(fresh, err)
	}
	defer r.StopAll(ctx)
	if _, fresh, err := r.Open(ctx, "@a:b", spaceName); err != nil || fresh {
		t.Error("it didn't stay:", fresh, err)
	}
	if _, err := r.Find("@c:b", spaceName); !errors.Is(err, ErrNoWorkspace) {
		t.Error("someone else got in:", err)
	}
	run := func(c Command) (string, *Ended) {
		t.Helper()
		var out bytes.Buffer
		ended, err := w.Run(ctx, c, &out)
		if err != nil {
			t.Fatal(err)
		}
		return out.String(), ended
	}

	// Files and folders stay, and so does where it was.
	big := strings.Repeat("0123456789abcdef", 200_000) // more than fits on the way at once
	if err := w.Put(ctx, "site/big.txt", strings.NewReader(big)); err != nil {
		t.Fatal(err)
	}
	var back bytes.Buffer
	if err := w.Get(ctx, "site/big.txt", &back); err != nil || back.String() != big {
		t.Error("a file changed on the way:", back.Len(), err)
	}
	if out, e := run(Command{Command: "cd site && echo $GREETING && exit 3", Env: map[string]string{"GREETING": "hi"}}); out != "hi\n" || e.Exit != 3 || e.Folder != "site" {
		t.Errorf("%q %+v", out, e)
	}
	if out, e := run(Command{Command: "cat big.txt", Folder: "site"}); out != big || e.Exit != 0 {
		t.Errorf("%d %+v", len(out), e)
	}
	for _, path := range []string{"../x", "/etc/passwd"} {
		var bad BadRequest
		if err := w.Get(ctx, path, io.Discard); !errors.As(err, &bad) {
			t.Error(path, err)
		}
	}

	// One that takes too long ends, and one that was stopped as well.
	start := time.Now()
	if _, e := run(Command{Command: "sleep 30", Seconds: 1}); !e.Late || time.Since(start) > 10*time.Second {
		t.Errorf("%+v", e)
	}
	soon, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop()
	if _, err := w.Run(soon, Command{Command: "sleep 31"}, io.Discard); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	time.Sleep(500 * time.Millisecond)
	if out, _ := run(Command{Command: "pgrep -f 'sleep 3[01]' || echo none"}); !strings.Contains(out, "none") {
		// pgrep finds the shell it's in, as that has the words too.
		if n := len(strings.Fields(out)); n > 1 {
			t.Error("something was left running:", out)
		}
	}

	// A program that's left running answers by its port.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ln.Close()
	run(Command{Command: fmt.Sprintf("echo hello > index.html; python3 -m http.server %s > log 2>&1 & sleep 1", port), Folder: "site"})
	window := &http.Client{Transport: &http.Transport{DialContext: w.Window}}
	resp, err := window.Get("http://localhost:" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := io.ReadAll(resp.Body); string(body) != "hello\n" {
		t.Errorf("%q", body)
	}
	if _, err := window.Get("http://example.com/"); err == nil || !strings.Contains(err.Error(), "may not reach") {
		t.Error(err)
	}
	run(Command{Command: "pkill -f 'http.server " + port + "'; true"})
}

func TestWorkspaceSites(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "packages") }))
	defer site.Close()
	was := outside
	defer func() { outside = was }()
	outside = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", site.Listener.Addr().String())
	}
	r := New(here(t), t.TempDir(), "")
	w, _, err := r.Open(t.Context(), "@a:b", spaceName)
	if err != nil {
		t.Fatal(err)
	}
	defer r.StopAll(t.Context())
	get := `python3 -c "import urllib.request as u; print(u.urlopen('http://pypi.org/').read().decode())" 2>&1 | tail -1`
	var out bytes.Buffer
	ended, err := w.Run(t.Context(), Command{Command: get, Sites: []string{"PyPI.org"}}, &out)
	if err != nil || strings.TrimSpace(out.String()) != "packages" || len(ended.Refused) != 0 {
		t.Errorf("%q %+v %v", out.String(), ended, err)
	}
	// Only for as long as that ran.
	out.Reset()
	ended, err = w.Run(t.Context(), Command{Command: get}, &out)
	if err != nil || !strings.Contains(out.String(), "403") || fmt.Sprint(ended.Refused) != "[pypi.org]" {
		t.Errorf("%q %+v %v", out.String(), ended, err)
	}
}

func TestWorkspacesMakeRoom(t *testing.T) {
	f := &fake{}
	f.attach = func(context.Context) (io.ReadWriteCloser, error) {
		ours, theirs := net.Pipe()
		pipe.New(theirs, nil)
		return ours, nil
	}
	r := New(f, t.TempDir(), "")
	first := ""
	for i := range spacesEach + 1 {
		name := fmt.Sprintf("%s%d", spaceName, i)
		w, _, err := r.Open(t.Context(), "@a:b", name)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = name
		} else {
			w.begin(nil)
		}
	}
	if _, err := r.Find("@a:b", first); err == nil {
		t.Error("the one that waited longest is still there")
	}
	var bad BadRequest
	if _, _, err := r.Open(t.Context(), "@a:b", spaceName+"x"); !errors.As(err, &bad) {
		t.Error("one that's in use was stopped:", err)
	}
	for _, s := range f.specs {
		if s.Network != "none" || !s.Limits.ReadOnly || s.Limits.Memory == 0 {
			t.Errorf("%+v", s)
		}
	}
	r.StopAll(t.Context())
	if len(r.spaces) != 0 {
		t.Error("some are left")
	}
}

// TestRealWorkspace is the same in real Docker, with the real image.
func TestRealWorkspace(t *testing.T) {
	if os.Getenv("HONEYCOMB_SANDBOX_IMAGE") == "" {
		t.Skip("no image to try")
	}
	d, err := docker.New()
	if err != nil {
		t.Fatal(err)
	}
	r := New(d, t.TempDir(), "")
	w, _, err := r.Open(t.Context(), "@a:x", spaceName)
	if err != nil {
		t.Fatal(err)
	}
	defer r.StopAll(context.WithoutCancel(t.Context()))
	run := func(command string, sites ...string) string {
		t.Helper()
		var out bytes.Buffer
		ended, err := w.Run(t.Context(), Command{Command: command, Seconds: 240, Sites: sites}, &out)
		if err != nil {
			t.Fatal(command, err)
		}
		return fmt.Sprintf("%s[%d]", out.String(), ended.Exit)
	}
	if got := run("mkdir -p app && cd app && npm init -y >/dev/null && npm install --silent is-odd@3.0.1 2>&1; node -e 'console.log(require(\"is-odd\")(3))'", "registry.npmjs.org"); got != "true\n[0]" {
		t.Error("npm:", got)
	}
	if got := run("pip install -q --user tomli-w 2>&1; python -c 'import tomli_w; print(1)'", "pypi.org", "files.pythonhosted.org"); got != "1\n[0]" {
		t.Error("pip:", got)
	}
	// What was installed is still there, and can start.
	if got := run("cd app && ls node_modules && printf '#!/bin/sh\necho started' > x && chmod +x x && ./x"); got != "is-number\nis-odd\nstarted\n[0]" {
		t.Error(got)
	}
	// What some projects are built with. Swarm allows the same sites.
	tools := "bash /opt/tools.sh java go dotnet 2>&1 | tail -5; "
	if got := run(tools, "api.adoptium.net", "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com", "go.dev", "dl.google.com", "builds.dotnet.microsoft.com", "ci.dot.net"); got != "[0]" {
		t.Error("tools:", got)
	}
	if got := run("java -version 2>&1 | grep -c Temurin; go version | cut -d' ' -f1-2; dotnet --list-sdks | wc -l; mkdir -p hi && cd hi && printf 'package main\nfunc main() { println(7) }\n' > main.go && go run main.go 2>&1"); got != "2\ngo version\n1\n7\n[0]" {
		t.Error("tools don't work:", got)
	}
	// There's no way out besides, and none into what keeps it.
	for name, command := range map[string]string{
		"a site":            "curl -sS -m 5 https://example.com/ -o /dev/null",
		"past the proxy":    "curl -sS -m 5 --noproxy '*' https://1.1.1.1/ -o /dev/null",
		"the server":        "curl -sS -m 5 --noproxy '*' http://172.17.0.1/ -o /dev/null",
		"its own line":      "echo x > /proc/1/fd/1",
		"the root":          "touch /etc/x",
		"another user":      "su -c true",
		"stopping its host": "kill -9 1 && sleep 1 && ! kill -0 1",
	} {
		if got := run(command + " 2>/dev/null"); got == "[0]" {
			t.Errorf("got to %s", name)
		}
	}
	run("cd app && python -m http.server 5173 >/dev/null 2>&1 & sleep 2")
	resp, err := (&http.Client{Transport: &http.Transport{DialContext: w.Window}}).Get("http://localhost:5173/package.json")
	if err != nil || resp.StatusCode != 200 {
		t.Error("the app doesn't answer:", err)
	}
	// One that takes all the memory there is doesn't take the server's.
	run("python -c 'x = [bytearray(1 << 28) for _ in range(200)]' 2>&1")
	w.Stop(t.Context())
	if _, err := r.Find("@a:x", spaceName); err == nil {
		t.Error("it's still there")
	}
}
