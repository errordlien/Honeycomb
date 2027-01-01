package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func withWindows(t *testing.T, f *fake, built time.Time) (*Runner, string) {
	t.Helper()
	dir := t.TempDir()
	r := New(f, filepath.Join(dir, "sandbox"), "/host/sandbox")
	r.UseWindows(filepath.Join(dir, "windows"), "/host/windows")
	base := filepath.Join(dir, "windows", "base")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	about := fmt.Sprintf(`{"windows":"Microsoft Windows Server 2025","domain":"hive.test","minutes":%d,"built":%d}`, 180*24*60, built.Unix())
	if err := os.WriteFile(filepath.Join(base, "about.json"), []byte(about), 0o644); err != nil {
		t.Fatal(err)
	}
	return r, dir
}

func TestWindows(t *testing.T) {
	f := &fake{reply: `{"output":"hi","refused":["made up"]}`}
	r, _ := withWindows(t, f, time.Now())
	job := Job{System: Windows, Language: "powershell", Code: "1"}
	res, err := r.Run(t.Context(), "@a:x", job, nil)
	if err != nil || res.Output != "hi" || len(res.Refused) != 0 {
		t.Fatal(res, err)
	}
	f.mu.Lock() // the next copy is being started
	spec := f.specs[0]
	f.mu.Unlock()
	if l := spec.Limits; l == nil || !l.ReadOnly || l.Memory == 0 || !slices.Equal(l.CapAdd, []string{"SETUID", "SETGID"}) ||
		!slices.Equal(spec.Devices, []string{"/dev/kvm"}) || !strings.HasPrefix(spec.Network, "honeycomb-run-") || len(spec.Ports) != 0 {
		t.Errorf("%+v", spec)
	}
	for _, b := range spec.Binds {
		if !strings.HasSuffix(b, ":ro") && !strings.HasSuffix(b, "/disk:/storage") {
			t.Error("can write to", b)
		}
	}
	// The next one is started already, and goes when it isn't wanted any more.
	waiting := func() bool { r.windows.mu.Lock(); defer r.windows.mu.Unlock(); return r.windows.spare != nil }
	for range 200 {
		if waiting() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !waiting() {
		t.Fatal("no copy for the next run")
	}
	// One without a domain is no use to a job that needs one.
	job.System = WindowsDomain
	if _, err := r.Run(t.Context(), "@a:x", job, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if got := f.specs[2].Env; !slices.Contains(spec.Env, "DISK=disk") || !slices.Contains(got, "DISK=domain") {
		t.Error("started with", spec.Env, got)
	}
	f.mu.Unlock()
	for range 200 {
		if waiting() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.Forget()
	if f.mu.Lock(); len(f.networks) != 0 || len(f.removed) < 4 {
		t.Error("left over:", f.networks, f.removed)
	}
	f.mu.Unlock()
}

func TestWindowsRefuses(t *testing.T) {
	r, dir := withWindows(t, &fake{}, time.Now().Add(-181*24*time.Hour))
	var bad BadRequest
	for _, job := range []Job{
		{System: Windows, Language: "python", Code: "1"},
		{System: "beos", Language: "powershell", Code: "1"},
		{System: Windows, Language: "powershell", Code: "1"}, // the evaluation is over
	} {
		if _, err := r.Run(t.Context(), "@a:x", job, nil); !errors.As(err, &bad) {
			t.Errorf("%+v: %v", job, err)
		}
	}
	if s := r.WindowsNow(t.Context()); !s.Ended || s.Ready {
		t.Errorf("%+v", s)
	}
	// Its container is gone, so it isn't being installed whatever that last said.
	os.WriteFile(filepath.Join(dir, "windows", "status.json"), []byte(`{"state":"building","detail":"Downloading"}`), 0o644)
	if s := r.WindowsNow(t.Context()); s.Building || !strings.Contains(s.Detail, "interrupted") {
		t.Errorf("%+v", s)
	}
}
