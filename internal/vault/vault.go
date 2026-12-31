// Package vault keeps files for people's apps, such as Swarm's chats. The
// apps encrypt them first, so Honeycomb only sees random names, sizes and
// times.
package vault

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

const (
	// MaxItem leaves room for a 20 MB picture with its encryption.
	MaxItem = 32 << 20
	// spare is left free on the disk, which the databases share.
	spare = 2 << 30
	// uploads is how many files one person can send at once.
	uploads = 4
	// maxItems keeps the list of names a sensible size.
	maxItems = 50_000
)

var (
	ErrMissing = errors.New("there's nothing under that name")
	// ErrChanged means another device got there first.
	ErrChanged = errors.New("that has changed since")
	ErrFull    = errors.New("your storage on this server is full")
	ErrDisk    = errors.New("the server is running out of disk space")
	ErrBusy    = errors.New("too many uploads at once")
	ErrName    = errors.New("that isn't a name for a file here")
)

var (
	nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,99}$`)
	// Apps are listed, so a typo doesn't quietly start a second store.
	apps = map[string]bool{"swarm": true}
)

// Item is one stored file. The tag is new with every change.
type Item struct {
	Tag  string `json:"tag"`
	Size int64  `json:"size"`
}

// List is everything one app keeps for one person.
type List struct {
	// At changes whenever anything does.
	At    string          `json:"at"`
	Items map[string]Item `json:"items"`
	Used  int64           `json:"used"`
	Limit int64           `json:"limit"`
}

// Store is the folder that holds it all.
type Store struct {
	dir string
	// limit is how much one person can keep, over all their apps.
	limit int64
	mu    sync.Mutex
	users map[string]*person
	// still is held for reading by whatever changes files, and for writing
	// while a backup copies them.
	still sync.RWMutex
}

// person has one lock for all their apps, because they share the limit.
type person struct {
	mu    sync.Mutex
	name  string
	dir   string
	shelf map[string]*shelf
	busy  chan struct{}
}

// shelf is one app's part, loaded from index.json. Each file is stored as
// <name>.<tag>, so a crash between writing it and the index loses nothing.
type shelf struct {
	Items map[string]Item `json:"items"`
	at    string
	// changed closes at the next change.
	changed chan struct{}
}

// New opens the store. Each person can keep up to limit bytes.
func New(dir string, limit int64) *Store {
	// What was still arriving when Honeycomb last stopped.
	os.RemoveAll(filepath.Join(dir, "incoming"))
	return &Store{dir: dir, limit: limit, users: map[string]*person{}}
}

// On tells whether there's any room at all.
func (s *Store) On() bool { return s != nil && s.limit > 0 }

func newTag() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Store) person(user string) *person {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.users[user]
	if !ok {
		h := sha256.Sum256([]byte(user))
		p = &person{name: user, dir: filepath.Join(s.dir, hex.EncodeToString(h[:16])), shelf: map[string]*shelf{}, busy: make(chan struct{}, uploads)}
		s.users[user] = p
	}
	return p
}

// open loads an app's shelf. The person must be locked.
func (p *person) open(app string) (*shelf, error) {
	if !apps[app] {
		return nil, ErrName
	}
	if sh, ok := p.shelf[app]; ok {
		return sh, nil
	}
	sh := &shelf{Items: map[string]Item{}, at: newTag(), changed: make(chan struct{})}
	dir := filepath.Join(p.dir, app)
	data, err := os.ReadFile(filepath.Join(dir, "index.json"))
	switch {
	case err == nil:
		if err := json.Unmarshal(data, sh); err != nil {
			return nil, fmt.Errorf("the list of stored files is damaged: %w", err)
		}
		if sh.Items == nil {
			sh.Items = map[string]Item{}
		}
		sh.sweep(dir)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	p.shelf[app] = sh
	return sh, nil
}

// sweep deletes files that a crash left out of the index. It also drops
// names whose file is gone: a backup copies the two at different moments.
func (sh *shelf) sweep(dir string) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	there := map[string]bool{}
	for _, f := range files {
		there[f.Name()] = true
	}
	for name, it := range sh.Items {
		if !there[name+"."+it.Tag] {
			delete(sh.Items, name)
		}
	}
	for _, f := range files {
		if f.Name() == "index.json" {
			continue
		}
		name, tag, _ := strings.Cut(f.Name(), ".")
		if it, ok := sh.Items[name]; !ok || it.Tag != tag {
			os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}

func (p *person) used() (int64, error) {
	var n int64
	for app := range apps {
		sh, err := p.open(app)
		if err != nil {
			return 0, err
		}
		for _, it := range sh.Items {
			n += it.Size
		}
	}
	return n, nil
}

// save writes the index with one change made, and only then keeps the change.
func (p *person) save(app string, sh *shelf, name string, it *Item) error {
	next := make(map[string]Item, len(sh.Items)+1)
	for k, v := range sh.Items {
		next[k] = v
	}
	if it != nil {
		next[name] = *it
	} else {
		delete(next, name)
	}
	data, err := json.Marshal(shelf{Items: next})
	if err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(filepath.Join(p.dir, app, "index.json"), data, 0o600); err != nil {
		return err
	}
	old, had := sh.Items[name]
	sh.Items, sh.at = next, newTag()
	close(sh.changed)
	sh.changed = make(chan struct{})
	if had {
		os.Remove(p.path(app, name, old.Tag))
	}
	return nil
}

func (p *person) path(app, name, tag string) string {
	return filepath.Join(p.dir, app, name+"."+tag)
}

// List says what's there. If that's still what it was at after, it first
// waits for a change, for up to wait.
func (s *Store) List(ctx context.Context, user, app, after string, wait time.Duration) (List, error) {
	p := s.person(user)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for waited := false; ; waited = true {
		p.mu.Lock()
		sh, err := s.shelf(p, app)
		if err != nil {
			p.mu.Unlock()
			return List{}, err
		}
		if sh.at != after || waited {
			used, err := p.used()
			// The map is replaced on a change, never written to.
			out := List{At: sh.at, Items: sh.Items, Used: used, Limit: s.limit}
			p.mu.Unlock()
			return out, err
		}
		changed := sh.changed
		p.mu.Unlock()
		select {
		case <-changed:
		case <-timer.C:
		case <-ctx.Done():
			return List{}, ctx.Err()
		}
	}
}

// shelf is open, kept apart from a backup because opening can tidy up.
func (s *Store) shelf(p *person, app string) (*shelf, error) {
	if sh, ok := p.shelf[app]; ok {
		return sh, nil
	}
	s.still.RLock()
	defer s.still.RUnlock()
	return p.open(app)
}

// Get opens a file and says which version it is. The caller closes it.
func (s *Store) Get(user, app, name string) (*os.File, string, error) {
	p := s.person(user)
	p.mu.Lock()
	defer p.mu.Unlock()
	sh, err := s.shelf(p, app)
	if err != nil {
		return nil, "", err
	}
	it, ok := sh.Items[name]
	if !ok {
		return nil, "", ErrMissing
	}
	f, err := os.Open(p.path(app, name, it.Tag))
	return f, it.Tag, err
}

// room says whether size more bytes can go under name, in place of version
// was. The person must be locked.
func (s *Store) room(p *person, app, name, was string, size int64) (*shelf, error) {
	sh, err := s.shelf(p, app)
	if err != nil {
		return nil, err
	}
	old := sh.Items[name]
	if old.Tag != was {
		return nil, ErrChanged
	}
	used, err := p.used()
	if err != nil {
		return nil, err
	}
	// Making something smaller is always fine, also after the limit was lowered.
	if (size > old.Size && used-old.Size+size > s.limit) || (was == "" && len(sh.Items) >= maxItems) {
		return nil, ErrFull
	}
	return sh, nil
}

// Put stores what body holds, if the version there now is was, or if was is
// empty and there's none. It returns the new version. size is what the app
// says it's sending, or below zero.
func (s *Store) Put(user, app, name, was string, body io.Reader, size int64) (string, error) {
	if !nameRe.MatchString(name) {
		return "", ErrName
	}
	p := s.person(user)
	select {
	case p.busy <- struct{}{}:
		defer func() { <-p.busy }()
	default:
		return "", ErrBusy
	}
	// Once before reading it all, and again after.
	p.mu.Lock()
	_, err := s.room(p, app, name, was, max(size, 0))
	p.mu.Unlock()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "incoming"), 0o700); err != nil {
		return "", err
	}
	if free, err := freeSpace(s.dir); err == nil && free < spare {
		return "", ErrDisk
	}
	tmp, err := os.CreateTemp(filepath.Join(s.dir, "incoming"), "")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	n, err := io.Copy(tmp, body)
	if err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	sh, err := s.room(p, app, name, was, n)
	if err != nil {
		return "", err
	}
	s.still.RLock()
	defer s.still.RUnlock()
	it := Item{Tag: newTag(), Size: n}
	if err := os.MkdirAll(filepath.Join(p.dir, app), 0o700); err != nil {
		return "", err
	}
	// So the admin can tell whose folder it is.
	owner := filepath.Join(p.dir, "owner")
	if _, err := os.Stat(owner); err != nil {
		if err := os.WriteFile(owner, []byte(p.name+"\n"), 0o600); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp.Name(), p.path(app, name, it.Tag)); err != nil {
		return "", err
	}
	if err := p.save(app, sh, name, &it); err != nil {
		os.Remove(p.path(app, name, it.Tag))
		return "", err
	}
	return it.Tag, nil
}

// Delete removes a file, if it's still version was.
func (s *Store) Delete(user, app, name, was string) error {
	p := s.person(user)
	p.mu.Lock()
	defer p.mu.Unlock()
	sh, err := s.shelf(p, app)
	if err != nil {
		return err
	}
	it, ok := sh.Items[name]
	if !ok {
		return ErrMissing
	}
	if it.Tag != was {
		return ErrChanged
	}
	s.still.RLock()
	defer s.still.RUnlock()
	return p.save(app, sh, name, nil)
}

// Snapshot puts everything as it is this moment in dir, for a backup. The
// files are linked rather than copied where the disk can do that.
func (s *Store) Snapshot(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	s.still.Lock()
	defer s.still.Unlock()
	return filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path == s.dir {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(s.dir, path)
		if err != nil {
			return err
		}
		if rel == "incoming" {
			return filepath.SkipDir
		}
		to := filepath.Join(dir, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o700)
		}
		if os.Link(path, to) == nil {
			return nil
		}
		// Copies take room, and the databases are often on the same disk.
		if st, err := d.Info(); err != nil {
			return err
		} else if free, err := freeSpace(dir); err == nil && free < 256<<20+uint64(st.Size()) {
			return fmt.Errorf("not enough free space to copy what apps keep here: %w", ErrDisk)
		}
		from, err := os.Open(path)
		if err != nil {
			return err
		}
		defer from.Close()
		out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, from); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

func freeSpace(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}
