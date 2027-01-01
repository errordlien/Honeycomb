package sandbox

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/images"
	"github.com/errordlien/honeycomb/internal/settings"
)

// For code that only works on Windows, such as the ActiveDirectory module, there
// is a Windows Server in a virtual machine. dockur's image installs it once
// (windows/build.py). Every run then starts a copy that's thrown away afterwards
// (windows/vm.py), in a container with no rights, whose only device is /dev/kvm.
// Starting takes a while, so after a run the next copy is started already, and
// waits some minutes for someone to need it.

// Windows is Job.System for this, and WindowsDomain for the one that's the
// server of a test domain with made-up people in it.
const (
	Windows       = "windows"
	WindowsDomain = "windows-domain"
)

//go:embed windows
var windowsFiles embed.FS

// windowsImage has QEMU, and knows how to install Windows.
func windowsImage() string { return images.Get("windows") }

// WindowsImage is for who downloads it.
func WindowsImage() string { return windowsImage() }

const (
	setupName = "honeycomb-windows-setup"
	// spareFor is how long a copy waits for the next run. vm.py stops by itself
	// at half an hour, for when Honeycomb isn't there to do it.
	spareFor = 15 * time.Minute
	// bootFor is how long Windows may take to start.
	bootFor = 6 * time.Minute

	// Room on the server's disk, to install and for a run.
	setupRoom = 45 << 30
	runRoom   = 8 << 30
	// vmExtra is for QEMU and the files on their way, beside Windows' own memory.
	vmExtra = 2 << 30
)

type windows struct {
	// local and host are the folder with the installed Windows, as seen here
	// and by Docker. Without them there's none.
	local, host string
	turn        chan struct{}

	mu    sync.Mutex
	spare *vm
	// era changes when what's being started isn't wanted any more.
	era int
}

// UseWindows says where the installed Windows is kept.
func (r *Runner) UseWindows(local, host string) { r.windows.local, r.windows.host = local, host }

// vm is one copy of Windows, and the closed network it's on.
type vm struct {
	gate
	name, id string
	domain   bool
	timer    *time.Timer
}

// WindowsState is how the Windows sandbox is doing.
type WindowsState struct {
	// Ready is whether runs can use it.
	Ready bool `json:"ready"`
	// Building is whether it's being installed, and Detail how that goes, or why
	// it failed.
	Building bool   `json:"building"`
	Detail   string `json:"detail,omitempty"`
	// Name is which Windows it is.
	Name    string   `json:"name,omitempty"`
	Modules []string `json:"modules,omitempty"`
	// Domain is the test domain's name. One installed by an older Honeycomb has none.
	Domain string `json:"domain,omitempty"`
	// Until is when Microsoft's evaluation ends, and Ended whether it has.
	Until time.Time `json:"until,omitzero"`
	Ended bool      `json:"ended,omitempty"`
}

// WindowsNow looks up how it's doing.
func (r *Runner) WindowsNow(ctx context.Context) WindowsState {
	var s WindowsState
	if r.windows.local == "" {
		return s
	}
	var about struct {
		Windows string
		Domain  string
		Modules []string
		Minutes int64
		Built   int64
	}
	if data, err := os.ReadFile(filepath.Join(r.windows.local, "base", "about.json")); err == nil && json.Unmarshal(data, &about) == nil {
		s.Name, s.Modules = strings.TrimPrefix(about.Windows, "Microsoft "), about.Modules
		s.Domain = about.Domain
		if about.Minutes > 0 { // none for a licensed one
			s.Until = time.Unix(about.Built, 0).Add(time.Duration(about.Minutes) * time.Minute)
			s.Ended = time.Now().After(s.Until)
		}
		s.Ready = !s.Ended
	}
	var status struct{ State, Detail string }
	if data, err := os.ReadFile(filepath.Join(r.windows.local, "status.json")); err != nil || json.Unmarshal(data, &status) != nil {
		return s
	}
	switch status.State {
	case "failed":
		s.Detail = status.Detail
	case "building":
		info, err := r.docker.Inspect(ctx, setupName)
		if s.Building = err == nil && info.State.Running; s.Building {
			s.Detail = status.Detail
		} else {
			s.Detail = "Installing Windows was interrupted."
		}
	}
	return s
}

// BuildWindows starts installing it, which goes on by itself in a container of
// its own. An installed one stays in use until the new one is done.
func (r *Runner) BuildWindows(ctx context.Context, log func(string, ...any)) error {
	w := &r.windows
	if r.WindowsNow(ctx).Building {
		return errors.New("Windows is being installed already")
	}
	if err := os.MkdirAll(filepath.Join(w.local, "new"), 0o755); err != nil {
		return err
	}
	if free := room64(w.local); free < setupRoom {
		// What an interrupted try left is used again, so it isn't counted.
		if info, err := os.Stat(filepath.Join(w.local, "new", "custom.iso")); err != nil || free+info.Size() < setupRoom {
			return fmt.Errorf("installing Windows needs %d GB free where Honeycomb keeps its data, and there's %d GB", setupRoom>>30, free>>30)
		}
	}
	memory, err := vmMemory()
	if err != nil {
		return err
	}
	log("Checking that this server can run virtual machines")
	if err := r.checkKVM(ctx); err != nil {
		return err
	}
	if err := w.writeTools(); err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(filepath.Join(w.local, "status.json"), []byte(`{"state":"building","detail":"Starting"}`), 0o644); err != nil {
		return err
	}
	r.docker.Remove(ctx, setupName)
	id, err := r.docker.Create(ctx, docker.ContainerSpec{
		Name:       setupName,
		Image:      windowsImage(),
		Entrypoint: []string{"/usr/bin/tini", "-s", "--", "python3", "/opt/honeycomb/build.py"},
		Env:        vmEnv(memory),
		Labels:     map[string]string{docker.ManagedLabel: "true"},
		Binds:      []string{w.host + ":/windows", filepath.Join(w.host, "new") + ":/storage", filepath.Join(w.host, "tools") + ":/opt/honeycomb:ro"},
		// Docker's usual network, where none of Honeycomb's services are.
		Network: "bridge",
		Devices: []string{"/dev/kvm"},
		Restart: "no",
	})
	if err == nil {
		err = r.docker.Start(ctx, id)
	}
	if err != nil {
		os.Remove(filepath.Join(w.local, "status.json"))
	}
	return err
}

// RemoveWindows deletes it, and stops installing it.
func (r *Runner) RemoveWindows(ctx context.Context) error {
	if err := r.docker.Remove(ctx, setupName); err != nil {
		return err
	}
	// The run that's using it, if there is one, ends first.
	if err := take(ctx, r.windows.turn); err != nil {
		return err
	}
	defer func() { <-r.windows.turn }()
	r.dropSpare()
	return os.RemoveAll(r.windows.local)
}

// checkKVM tries whether containers here can use the processor's own support
// for virtual machines. Without it Windows would take hours to start.
func (r *Runner) checkKVM(ctx context.Context) error {
	ctx, done := context.WithTimeout(ctx, time.Minute)
	defer done()
	no := errors.New("this server can't run virtual machines: it has no /dev/kvm. Turn on virtualisation in its BIOS (Intel VT-x or AMD-V, sometimes called SVM). On Unraid, also turn on VMs under Settings, VM Manager. If this server is itself a virtual machine, turn on nested virtualisation where it runs")
	id, err := r.docker.Create(ctx, docker.ContainerSpec{
		Name:       "honeycomb-kvm-" + settings.RandomString(8),
		Image:      windowsImage(),
		Entrypoint: []string{"python3", "-I", "-c", "import fcntl; print(fcntl.ioctl(open('/dev/kvm', 'r+b', buffering=0), 0xAE00))"},
		Labels:     labels(),
		Network:    docker.NoNetwork,
		Devices:    []string{"/dev/kvm"},
		Restart:    "no",
		// The image wants a volume at /storage, and would leave one behind.
		Limits: &docker.Limits{ReadOnly: true, Tmpfs: map[string]string{"/storage": "size=1m"}, Memory: 256 << 20, CPUs: 1, Pids: 32, LogMB: 1},
	})
	if err != nil {
		return err
	}
	defer r.docker.Remove(context.WithoutCancel(ctx), id)
	if err := r.docker.Start(ctx, id); err != nil {
		if strings.Contains(err.Error(), "/dev/kvm") {
			return no
		}
		return err
	}
	if code, err := r.docker.Wait(ctx, id); err != nil {
		return err
	} else if code != 0 {
		return no
	}
	return nil
}

// writeTools puts this Honeycomb's own scripts where the containers find them.
func (w *windows) writeTools() error {
	tools := filepath.Join(w.local, "tools")
	put := func(from fs.FS, path, to string) error {
		data, err := fs.ReadFile(from, path)
		if err != nil {
			return err
		}
		to = filepath.Join(tools, to)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if old, err := os.ReadFile(to); err == nil && slices.Equal(old, data) {
			return nil
		}
		return settings.WriteFileAtomic(to, data, 0o644)
	}
	if err := put(source, "image/run.py", "run.py"); err != nil {
		return err
	}
	return fs.WalkDir(windowsFiles, "windows", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return put(windowsFiles, path, strings.TrimPrefix(path, "windows/"))
	})
}

// room64 is how many bytes are free where path is.
func room64(path string) int64 {
	var s syscall.Statfs_t
	if syscall.Statfs(path, &s) != nil {
		return 0
	}
	return int64(s.Bavail) * int64(s.Bsize)
}

// vmMemory is how many MB Windows gets, which depends on what the server has to spare.
func vmMemory() (int, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "MemAvailable:" {
			kb, _ := strconv.Atoi(f[1])
			switch spare := kb >> 20; {
			case spare >= 20:
				return 8192, nil
			case spare >= 12:
				return 6144, nil
			case spare >= 7:
				return 4096, nil
			default:
				return 0, BadRequest(fmt.Sprintf("the Windows sandbox needs 7 GB of free memory, and this server has %d GB now", spare))
			}
		}
	}
	return 0, errors.New("couldn't tell how much memory is free")
}

func vmEnv(memory int) []string {
	return []string{fmt.Sprintf("MEMORY_MB=%d", memory), fmt.Sprintf("CPUS=%d", min(4, runtime.NumCPU()))}
}

// startVM starts a copy of Windows. It doesn't wait until that's ready: the copy
// finds its job by itself once it is.
func (r *Runner) startVM(ctx context.Context, domain bool) (_ *vm, err error) {
	w := &r.windows
	memory, err := vmMemory()
	if err != nil {
		return nil, err
	}
	name := settings.RandomString(16)
	v := &vm{name: name, domain: domain, gate: gate{network: "honeycomb-run-" + name}}
	dir := filepath.Join(r.local, name)
	disk := "disk"
	if domain {
		disk = "domain"
	}
	defer func() {
		if err != nil {
			r.stopVM(ctx, v)
		}
	}()
	if err := w.writeTools(); err != nil {
		return nil, err
	}
	// It isn't root in there, or not this server's. The folder above is closed.
	for path, mode := range map[string]os.FileMode{dir: 0o755, filepath.Join(dir, "in"): 0o755, filepath.Join(dir, "disk"): 0o777} {
		if err := os.MkdirAll(path, mode); err != nil {
			return nil, err
		}
		if err := os.Chmod(path, mode); err != nil {
			return nil, err
		}
	}
	if err := os.Chmod(r.local, 0o700); err != nil {
		return nil, err
	}
	if room64(dir) < runRoom {
		return nil, BadRequest("the server's disk is too full to start Windows")
	}
	if err := r.docker.CreateClosedNetwork(ctx, v.network, labels()); err != nil {
		return nil, err
	}
	v.id, err = r.docker.Create(ctx, docker.ContainerSpec{
		Name:       "honeycomb-run-" + name,
		Image:      windowsImage(),
		Entrypoint: []string{"/usr/bin/tini", "-s", "--", "python3", "-I", "/opt/honeycomb/vm.py"},
		Env:        append(vmEnv(memory), "DISK="+disk),
		Labels:     labels(),
		Binds: []string{
			filepath.Join(r.host, name, "in") + ":/in:ro",
			// The image wants a volume there, and would leave one behind each time.
			filepath.Join(r.host, name, "disk") + ":/storage",
			filepath.Join(w.host, "base") + ":/base:ro",
			filepath.Join(w.host, "tools") + ":/opt/honeycomb:ro",
		},
		Network: v.network,
		Devices: []string{"/dev/kvm"},
		Restart: "no",
		Limits: &docker.Limits{
			ReadOnly: true,
			// To stop being root once it has /dev/kvm.
			CapAdd: []string{"SETUID", "SETGID"},
			Tmpfs: map[string]string{
				"/work": fmt.Sprintf("rw,nosuid,nodev,noexec,size=%dm,mode=1777", workMB),
				"/tmp":  "rw,nosuid,nodev,noexec,size=16m,mode=1777",
			},
			Memory: int64(memory)<<20 + vmExtra, Pids: 256,
			LogMB: (maxReply >> 20) * 5 / 4,
		},
	})
	if err != nil {
		return nil, err
	}
	return v, r.docker.Start(ctx, v.id)
}

// stopVM removes a copy and everything that came with it.
func (r *Runner) stopVM(ctx context.Context, v *vm) {
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer done()
	if v.id != "" {
		if err := r.docker.Remove(ctx, v.id); err != nil {
			log.Printf("Sandbox: couldn't remove a finished Windows: %v", err)
		}
	}
	r.closeGate(ctx, &v.gate)
	if said, err := os.ReadFile(filepath.Join(r.local, v.name, "disk", "trouble")); err == nil {
		log.Printf("Sandbox: %s", said)
	}
	os.RemoveAll(filepath.Join(r.local, v.name))
}

// takeSpare gives the copy that's waiting, if it still is and is the right kind.
func (r *Runner) takeSpare(ctx context.Context, domain bool) *vm {
	w := &r.windows
	w.mu.Lock()
	v := w.spare
	w.spare = nil
	w.mu.Unlock()
	if v == nil {
		return nil
	}
	v.timer.Stop()
	if info, err := r.docker.Inspect(ctx, v.id); v.domain != domain || err != nil || !info.State.Running {
		r.stopVM(ctx, v)
		return nil
	}
	return v
}

// makeSpare starts a copy for the next run, unless Windows was turned off since
// era. The next run most likely needs the same kind.
func (r *Runner) makeSpare(era int, domain bool) {
	w := &r.windows
	w.mu.Lock()
	over := w.era != era
	w.mu.Unlock()
	if over {
		return
	}
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	v, err := r.startVM(ctx, domain)
	if err != nil {
		log.Printf("Sandbox: couldn't start Windows for the next run: %v", err)
		return
	}
	w.mu.Lock()
	// Someone may have been quicker, or it was turned off.
	unwanted := w.era != era || w.spare != nil
	if !unwanted {
		w.spare = v
		v.timer = time.AfterFunc(spareFor, func() {
			w.mu.Lock()
			mine := w.spare == v
			if mine {
				w.spare = nil
			}
			w.mu.Unlock()
			if mine {
				r.stopVM(context.Background(), v)
			}
		})
	}
	w.mu.Unlock()
	if unwanted {
		r.stopVM(ctx, v)
	}
}

// dropSpare stops the copy that's waiting, and one that's about to.
func (r *Runner) dropSpare() {
	w := &r.windows
	w.mu.Lock()
	w.era++
	v := w.spare
	w.spare = nil
	w.mu.Unlock()
	if v != nil {
		v.timer.Stop()
		r.stopVM(context.Background(), v)
	}
}

// inWindows runs a job in a copy of Windows.
func (r *Runner) inWindows(ctx context.Context, job Job, kept *folder) (*answer, error) {
	switch s := r.WindowsNow(ctx); {
	case s.Ended:
		return nil, BadRequest("the evaluation of Windows on this server has ended. Its admin can install it again under AI tools")
	case !s.Ready:
		return nil, BadRequest("there's no Windows on this server yet")
	case job.System == WindowsDomain && s.Domain == "":
		return nil, BadRequest("the Windows on this server has no test domain. Its admin can install it again under AI tools")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(job.Seconds)*time.Second+bootFor+2*time.Minute)
	defer cancel()
	domain := job.System == WindowsDomain
	v := r.takeSpare(ctx, domain)
	if v == nil {
		var err error
		if v, err = r.startVM(ctx, domain); errors.Is(err, docker.ErrNotFound) {
			return nil, errDownloading
		} else if err != nil {
			var bad BadRequest
			if errors.As(err, &bad) {
				return nil, err
			}
			return nil, fmt.Errorf("windows didn't start: %w", err)
		}
	}
	w := &r.windows
	w.mu.Lock()
	era := w.era
	w.mu.Unlock()
	defer func() {
		r.stopVM(ctx, v)
		go r.makeSpare(era, domain)
	}()
	if len(job.Sites) > 0 {
		if err := r.putGate(ctx, &v.gate, v.name, job.Sites); err != nil {
			return nil, gateProblem(err)
		}
	}
	// All at once, as it's waiting for this.
	in := filepath.Join(r.local, v.name, "in")
	next := filepath.Join(r.local, v.name, "next")
	if err := write(next, job, v.ip, kept); err != nil {
		return nil, err
	}
	if err := os.Rename(next, filepath.Join(in, "job")); err != nil {
		return nil, err
	}
	out, code, err := r.result(ctx, v.id)
	if err != nil {
		return nil, err
	}
	var res answer
	if json.Unmarshal(out, &res) != nil {
		return nil, fmt.Errorf("windows stopped without a result (exit code %d)", code)
	}
	if res.Problem != "" {
		return nil, BadRequest(res.Problem)
	}
	res.Refused = nil // only the gate knows
	if len(job.Sites) > 0 {
		res.Refused = r.refused(ctx, &v.gate)
	}
	return &res, nil
}
