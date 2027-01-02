package browser

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/box"
)

// TestShelf runs what the container runs, with a script for a browser.
func TestShelf(t *testing.T) {
	if _, err := exec.LookPath("socat"); err != nil {
		t.Skip("there's no socat here")
	}
	local := t.TempDir()
	r := New(nil, nil, local)
	o := r.of("@a:x")
	// Starts a browser that looks at what it has, signs in as who and waits to be told to end.
	run := func(who string, signal os.Signal) string {
		t.Helper()
		home := t.TempDir()
		fake := filepath.Join(home, "browser")
		os.WriteFile(fake, []byte(`#!/bin/sh
trap 'echo `+who+` > `+home+`/profile/Default/Cookies; exit 0' TERM
mkdir -p '`+home+`/profile/Default/Code Cache'
cat `+home+`/profile/Default/Cookies > `+home+`/had 2>/dev/null
echo big > '`+home+`/profile/Default/Code Cache/x'
touch `+home+`/up
while :; do sleep 0.05; done
`), 0o700)
		os.Mkdir(filepath.Join(home, "profile"), 0o700)
		s, err := r.openShelf(o, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		script := strings.NewReplacer("/profile", home+"/profile", "/headless-shell/headless-shell", fake, port, "19222").Replace(begin)
		ctx, done := context.WithTimeout(t.Context(), 20*time.Second)
		defer done()
		cmd := exec.CommandContext(ctx, "sh", "-c", script, net.JoinHostPort("127.0.0.1", shelfPort))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }()
		for i := 0; ; i++ {
			if _, err := os.Stat(filepath.Join(home, "up")); err == nil {
				break
			}
			if i > 200 {
				t.Fatal("it didn't start")
			}
			time.Sleep(20 * time.Millisecond)
		}
		cmd.Process.Signal(signal)
		cmd.Wait()
		if signal == syscall.SIGTERM {
			select {
			case <-s.saved:
			case <-time.After(5 * time.Second):
				t.Fatal("it handed nothing back")
			}
		}
		had, _ := os.ReadFile(filepath.Join(home, "had"))
		return strings.TrimSpace(string(had))
	}
	files := func() string {
		var names []string
		all, _ := os.ReadDir(local)
		for _, e := range all {
			names = append(names, strings.TrimPrefix(e.Name(), o.name))
			if data, err := os.ReadFile(filepath.Join(local, e.Name())); err == nil && !strings.HasPrefix(string(data), "HCS1") {
				t.Error("readable:", e.Name())
			}
		}
		return strings.Join(names, " ")
	}

	// What an earlier Honeycomb kept as it was.
	old := filepath.Join(local, o.name, "Default")
	os.MkdirAll(old, 0o700)
	os.WriteFile(filepath.Join(old, "Cookies"), []byte("zoe"), 0o600)
	if had := run("ann", syscall.SIGTERM); had != "zoe" || files() != " .brief" {
		t.Error(had, files())
	}
	key := box.NewKey()
	o.key = key
	if had := run("bob", syscall.SIGTERM); had != "ann" || files() != ".box" {
		t.Error(had, files())
	}
	// One that's killed leaves everything as it was.
	if had := run("eve", syscall.SIGKILL); had != "bob" {
		t.Error(had)
	}
	if had := run("cat", syscall.SIGTERM); had != "bob" {
		t.Error(had)
	}
	// Honeycomb started again.
	r = New(nil, nil, local)
	o = r.of("@a:x")
	if had := run("dan", syscall.SIGTERM); had != "" || files() != ".box .brief" {
		t.Error(had, files())
	}
	o.key = key
	if had := run("fay", syscall.SIGTERM); had != "cat" || files() != ".box" {
		t.Error(had, files())
	}
	o.key = box.NewKey()
	if had := run("gus", syscall.SIGTERM); had != "" {
		t.Error("opened with another key:", had)
	}
	// Half of it doesn't count.
	if err := r.save(strings.NewReader("half"), o); err == nil {
		t.Error("kept half of it")
	}
	if had := run("hal", syscall.SIGTERM); had != "gus" {
		t.Error(had)
	}
}
