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
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

const (
	// MaxItem leaves room for a 20 MB picture with its encryption.
	MaxItem = 32 << 20
	// MaxUser is how much one person can keep, over all their apps.
	MaxUser = 2 << 30
	// maxItems keeps the list of names a sensible size.
	maxItems = 50_000
)

var (
	ErrMissing = errors.New("there's nothing under that name")
	// ErrChanged means another device got there first.
	ErrChanged = errors.New("that has changed since")
	ErrFull    = fmt.Errorf("your storage on this server is full (%d GB)", MaxUser>>30)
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
	dir   string
	mu    sync.Mutex
	users map[string]*person
}

// person has one lock for all their apps, because they share the limit.
type person struct {
	mu    sync.Mutex
	dir   string
	shelf map[string]*shelf
}

// shelf is one app's part, loaded from index.json. Each file is stored as
// <name>.<tag>, so a crash between writing it and the index loses nothing.
type shelf struct {
	Items map[string]Item `json:"items"`
	at    string
	// changed closes at the next change.
	changed chan struct{}
}

func New(dir string) *Store { return &Store{dir: dir, users: map[string]*person{}} }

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
		p = &person{dir: filepath.Join(s.dir, hex.EncodeToString(h[:16])), shelf: map[string]*shelf{}}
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
		sh, err := p.open(app)
		if err != nil {
			p.mu.Unlock()
			return List{}, err
		}
		if sh.at != after || waited {
			used, err := p.used()
			// The map is replaced on a change, never written to.
			out := List{At: sh.at, Items: sh.Items, Used: used, Limit: MaxUser}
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

// Get reads a file and says which version it is.
func (s *Store) Get(user, app, name string) ([]byte, string, error) {
	p := s.person(user)
	p.mu.Lock()
	defer p.mu.Unlock()
	sh, err := p.open(app)
	if err != nil {
		return nil, "", err
	}
	it, ok := sh.Items[name]
	if !ok {
		return nil, "", ErrMissing
	}
	data, err := os.ReadFile(p.path(app, name, it.Tag))
	return data, it.Tag, err
}

// Put stores a file, if the one there now is version was, or none if was is
// empty. It returns the new version.
func (s *Store) Put(user, app, name, was string, data []byte) (string, error) {
	if !nameRe.MatchString(name) {
		return "", ErrName
	}
	p := s.person(user)
	p.mu.Lock()
	defer p.mu.Unlock()
	sh, err := p.open(app)
	if err != nil {
		return "", err
	}
	old := sh.Items[name]
	if old.Tag != was {
		return "", ErrChanged
	}
	used, err := p.used()
	if err != nil {
		return "", err
	}
	if used-old.Size+int64(len(data)) > MaxUser || (was == "" && len(sh.Items) >= maxItems) {
		return "", ErrFull
	}
	it := Item{Tag: newTag(), Size: int64(len(data))}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return "", err
	}
	if err := settings.WriteFileAtomic(p.path(app, name, it.Tag), data, 0o600); err != nil {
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
	sh, err := p.open(app)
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
	return p.save(app, sh, name, nil)
}
