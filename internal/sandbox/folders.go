package sandbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/box"
)

const (
	// keepFor is how long a folder waits for the next run.
	keepFor = 2 * time.Hour
	// Folders for each person, and for everyone. They're at most 24 MB, packed.
	foldersEach = 8
	foldersAll  = 48
)

// folder is what a session's last run left, packed by the container. It's never
// unpacked here, as whoever wrote the code decides what's in it. On the disk it's
// encrypted with a key that's only in memory, as the folders go when this stops.
type folder struct {
	id, user string
	path     string
	key      []byte
	turn     chan struct{}
	// Below here is guarded by folders.mu.
	users int
	// lost is set when it was to be deleted while a run was using it.
	lost  bool
	last  time.Time
	timer *time.Timer
}

// read gives what's in it, or nothing if there's none.
func (f *folder) read() ([]byte, error) {
	file, err := os.Open(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	plain, err := box.Reader(file, f.key)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(plain)
}

// save replaces what's kept. With nothing to keep, the next run starts afresh.
func (f *folder) save(data []byte) error {
	if len(data) == 0 {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	var out bytes.Buffer
	w, err := box.Writer(&out, f.key)
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	next := f.path + ".next"
	if err := os.WriteFile(next, out.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(next, f.path)
}

// folders are the ones that are kept, until nobody has used them for a while.
type folders struct {
	dir string
	key []byte
	mu  sync.Mutex
	all map[string]*folder
}

// of finds a person's folder, or makes room for it. Call done afterwards.
func (f *folders) of(user, session string) *folder {
	sum := sha256.Sum256([]byte(user + "\x00" + session))
	id := hex.EncodeToString(sum[:16])
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.all == nil {
		f.all = map[string]*folder{}
	}
	one := f.all[id]
	if one == nil {
		one = &folder{id: id, user: user, path: filepath.Join(f.dir, id), key: f.key, turn: make(chan struct{}, 1)}
		f.all[id] = one
	}
	one.users++
	if one.timer != nil {
		one.timer.Stop()
	}
	return one
}

// done starts the wait for the next run, and drops the oldest if there are too many.
func (f *folders) done(one *folder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	one.users--
	one.last = time.Now()
	if one.users > 0 {
		return
	}
	if one.lost {
		delete(f.all, one.id)
		os.Remove(one.path)
		return
	}
	one.timer = time.AfterFunc(keepFor, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if one.users == 0 && f.all[one.id] == one && time.Since(one.last) >= keepFor {
			f.drop(one)
		}
	})
	f.trim(foldersEach, func(o *folder) bool { return o.user == one.user })
	f.trim(foldersAll, func(*folder) bool { return true })
}

func (f *folders) trim(most int, which func(*folder) bool) {
	for {
		n := 0
		var oldest *folder
		for _, o := range f.all {
			if !which(o) {
				continue
			}
			n++
			if o.users == 0 && (oldest == nil || o.last.Before(oldest.last)) {
				oldest = o
			}
		}
		if n <= most || oldest == nil {
			return
		}
		f.drop(oldest)
	}
}

func (f *folders) drop(one *folder) {
	one.timer.Stop()
	delete(f.all, one.id)
	os.Remove(one.path)
}

func (f *folders) clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, one := range f.all {
		if one.users == 0 {
			f.drop(one)
		} else {
			one.lost = true
		}
	}
}
