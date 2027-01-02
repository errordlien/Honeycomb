package browser

import (
	"archive/tar"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/box"
)

// What a browser keeps, mostly sign-ins, is as good as a password. While it runs
// that's only in memory: the container fetches it from here when it starts, and
// hands it back when it ends. On the disk it's encrypted with a key that the
// person's Swarm brings along each time and that isn't kept here. Without one, it
// lasts until Honeycomb stops.

const (
	shelfPort = "3129"
	// full ends what a browser hands back, so that half of it never counts.
	full = "\nall of it\n"
	// patience is for a browser that handed nothing back, such as one that crashed.
	patience = 5 * time.Second
)

// cached is what sites keep for speed.
var cached = []string{"Cache", "Code Cache", "GPUCache", "DawnCache", "DawnGraphiteCache", "DawnWebGPUCache", "GrShaderCache", "ShaderCache", "GraphiteDawnCache", "CacheStorage", "ScriptCache"}

// begin is what the container runs: it gets what was kept, starts the browser,
// and hands everything back when that ends. $0 is where this is. A browser that
// didn't get its things doesn't start, or it would hand back less than there was.
var begin = `echo load | socat -t 60 - "TCP4:$0" | tar -x -C /profile || exit 1
rm -f /profile/Singleton*
socat TCP4-LISTEN:` + port + `,fork,reuseaddr TCP4:127.0.0.1:9223 &
/headless-shell/headless-shell "$@" &
browser=$!
trap 'kill -TERM $browser' TERM INT
wait $browser
while kill -0 $browser 2>/dev/null; do wait $browser; done
{ echo save; tar -c -C /profile --exclude='` + strings.Join(cached, "' --exclude='") + `' . && printf '\nall of it\n'; } | socat -u - "TCP4:$0"
`

// beginEmpty is what the container for one question runs: a browser with nothing
// in it, that hands nothing back.
var beginEmpty = `socat TCP4-LISTEN:` + port + `,fork,reuseaddr TCP4:127.0.0.1:9223 &
exec /headless-shell/headless-shell "$@"
`

// shelf is where one browser's things come from and go to, while it's up.
type shelf struct {
	net.Listener
	r *Runner
	o *one
	// saved hears of each time it handed them back.
	saved chan struct{}
}

func (r *Runner) openShelf(o *one, own string) (*shelf, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(own, shelfPort))
	if err != nil {
		return nil, err
	}
	s := &shelf{Listener: ln, r: r, o: o, saved: make(chan struct{}, 1)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.answer(conn)
		}
	}()
	return s, nil
}

func (s *shelf) answer(conn net.Conn) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Minute))
	in := bufio.NewReader(conn)
	ask, err := in.ReadString('\n')
	if err != nil {
		return
	}
	switch ask {
	case "load\n":
		if err := s.r.load(conn, s.o); err != nil {
			log.Printf("Browser: couldn't get what one kept, so it starts afresh: %v", err)
		}
	case "save\n":
		if err := s.r.save(in, s.o); err != nil {
			log.Printf("Browser: couldn't keep what one had, so its sign-ins are as they were before: %v", err)
		}
		select {
		case s.saved <- struct{}{}:
		default:
		}
	}
}

// keyFor is what a person's things are encrypted with, and the file they're in.
// Guarded by Runner.mu.
func (r *Runner) keyFor(o *one) (key []byte, path string) {
	if o.key != nil {
		return o.key, filepath.Join(r.local, o.name+".box")
	}
	return r.brief, filepath.Join(r.local, o.name+briefly)
}

// briefly is the end of the names of those that go when Honeycomb stops.
const briefly = ".brief"

func (r *Runner) load(to io.Writer, o *one) error {
	r.mu.Lock()
	key, path := r.keyFor(o)
	r.mu.Unlock()
	err := unseal(to, path, key)
	if errors.Is(err, fs.ErrNotExist) && key != nil {
		// Since this started it may have been used without the key.
		err = unseal(to, filepath.Join(r.local, o.name+briefly), r.brief)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return packOld(to, filepath.Join(r.local, o.name))
	}
	if errors.Is(err, box.ErrWrong) {
		// Nobody can open that any more.
		return errors.Join(err, tar.NewWriter(to).Close())
	}
	return err
}

func unseal(to io.Writer, path string, key []byte) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	plain, err := box.Reader(file, key)
	if err != nil {
		return err
	}
	_, err = io.Copy(to, plain)
	return err
}

// packOld is for the folder that an earlier Honeycomb kept as it was.
func packOld(to io.Writer, dir string) error {
	out := tar.NewWriter(to)
	if _, err := os.Stat(dir); err != nil {
		return out.Close()
	}
	skip := map[string]bool{}
	for _, name := range cached {
		skip[name] = true
	}
	if size(dir) > MaxKept/2 {
		// Sign-ins are more often elsewhere.
		for _, name := range []string{"Service Worker", "IndexedDB", "File System"} {
			skip[name] = true
		}
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		if d.IsDir() && skip[d.Name()] {
			return filepath.SkipDir
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(dir, path)
		head := &tar.Header{Name: filepath.ToSlash(name), Mode: 0o600, Size: info.Size(), ModTime: info.ModTime()}
		if d.IsDir() {
			head.Typeflag, head.Name, head.Mode, head.Size = tar.TypeDir, head.Name+"/", 0o700, 0
		}
		if err := out.WriteHeader(head); err != nil || d.IsDir() {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.Copy(out, file)
		return err
	})
	if err != nil {
		return err
	}
	return out.Close()
}

// save keeps what a browser handed back, if that's all of it.
func (r *Runner) save(from io.Reader, o *one) error {
	r.mu.Lock()
	key, path := r.keyFor(o)
	lasts := o.key != nil
	r.mu.Unlock()
	next := path + ".next"
	defer os.Remove(next)
	file, err := os.OpenFile(next, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	out, err := box.Writer(file, key)
	if err != nil {
		return err
	}
	end := &tail{to: out}
	if n, err := io.Copy(end, io.LimitReader(from, MaxKept+1)); err != nil {
		return err
	} else if n > MaxKept {
		return fmt.Errorf("it's more than %d MB", MaxKept>>20)
	}
	if string(end.held) != full {
		return errors.New("it was cut short")
	}
	if err := errors.Join(out.Close(), file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(next, path); err != nil {
		return err
	}
	if lasts {
		// Nothing is left now that someone with the disk could read.
		return errors.Join(os.RemoveAll(filepath.Join(r.local, o.name)), remove(filepath.Join(r.local, o.name+briefly)))
	}
	return nil
}

func remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// tail passes everything on but the last bytes, as many as full has.
type tail struct {
	to   io.Writer
	held []byte
}

func (t *tail) Write(data []byte) (int, error) {
	all := bytes.Join([][]byte{t.held, data}, nil)
	pass := max(0, len(all)-len(full))
	if _, err := t.to.Write(all[:pass]); err != nil {
		return 0, err
	}
	t.held = all[pass:]
	return len(data), nil
}
