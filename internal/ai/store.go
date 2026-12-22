// Package ai lets people connect AI assistants to their own chats over the
// Model Context Protocol (MCP). Each person makes their own API keys on the
// My account page. A key belongs to one Matrix account, and everything done
// with it goes through a Matrix session of that account alone, so it can't
// reach anyone else's chats.
package ai

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

const (
	keyPrefix     = "hny_"
	accessPrefix  = "hnyat_"
	refreshPrefix = "hnyrt_"

	maxKeys   = 20 // per person
	maxGrants = 20 // connected apps per key

	accessTTL = time.Hour
	// refreshGrace keeps a replaced refresh token working briefly, in case
	// the app never got the answer with the new one.
	refreshGrace = 2 * time.Minute
)

// Key is one API key. Only its hash is kept.
type Key struct {
	ID   string `json:"id"`
	User string `json:"user"`
	Name string `json:"name"`
	Hash string `json:"hash"`
	// Hint is the start of the key, so people can tell their keys apart.
	Hint string `json:"hint"`
	// CanSend allows answering chats; without it the key only reads.
	CanSend  bool      `json:"canSend"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"lastUsed"`
	// Public locks things so that only this key opens them (see lock.go).
	Public []byte `json:"public"`

	// seed opens what's locked to the key. It comes from the token a request
	// brought and is never written down.
	seed []byte
}

// Grant is an app that signed in with a key through the OAuth pages. It
// lives and dies with the key.
type Grant struct {
	KeyID       string    `json:"keyId"`
	App         string    `json:"app"`
	ClientHash  string    `json:"clientHash"`
	Access      string    `json:"access"`
	AccessUntil time.Time `json:"accessUntil"`
	Refresh     string    `json:"refresh"`
	PrevRefresh string    `json:"prevRefresh,omitempty"`
	PrevUntil   time.Time `json:"prevUntil"`
	// The API key's seed, each copy readable only with that token.
	AccessSeed  []byte    `json:"accessSeed,omitempty"`
	RefreshSeed []byte    `json:"refreshSeed,omitempty"`
	PrevSeed    []byte    `json:"prevSeed,omitempty"`
	Created     time.Time `json:"created"`
}

type stateFile struct {
	Keys   []Key   `json:"keys"`
	Grants []Grant `json:"grants"`
}

// store keeps keys and grants in one small file.
type store struct {
	path string
	mu   sync.Mutex
	cur  stateFile
}

func openStore(path string) (*store, error) {
	st := &store{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &st.cur); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return st, nil
}

// update changes a copy of the state and keeps it only once it's on disk.
func (st *store) update(fn func(*stateFile) error) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	next := stateFile{Keys: slices.Clone(st.cur.Keys), Grants: slices.Clone(st.cur.Grants)}
	if err := fn(&next); err != nil {
		return err
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o700); err != nil {
		return err
	}
	if err := settings.WriteFileAtomic(st.path, data, 0o600); err != nil {
		return err
	}
	st.cur = next
	return nil
}

func hash(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

var (
	errBadToken = errors.New("that API key or token isn't valid; it may have been deleted")
	errNoKey    = errors.New("no such key")
)

// lookup finds the key behind a bearer token: the API key itself, or an
// access token an app got by signing in with one. Tokens are long and
// random, and compared by hash, so timing tells an attacker nothing.
func (st *store) lookup(token string) (Key, error) {
	h := hash(token)
	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	id := ""
	var seed []byte
	switch {
	case strings.HasPrefix(token, keyPrefix):
		for _, k := range st.cur.Keys {
			if k.Hash == h {
				k.seed = seedOf(token)
				return k, nil
			}
		}
	case strings.HasPrefix(token, accessPrefix):
		for _, g := range st.cur.Grants {
			if g.Access == h && now.Before(g.AccessUntil) {
				id, seed = g.KeyID, unwrapSeed(token, g.AccessSeed)
			}
		}
	}
	for _, k := range st.cur.Keys {
		if id != "" && k.ID == id {
			k.seed = seed
			return k, nil
		}
	}
	return Key{}, errBadToken
}

func (st *store) byID(id string) (Key, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, k := range st.cur.Keys {
		if k.ID == id {
			return k, true
		}
	}
	return Key{}, false
}

func (st *store) keysOf(user string) []Key {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []Key
	for _, k := range st.cur.Keys {
		if k.User == user {
			out = append(out, k)
		}
	}
	return out
}

// outdated lists people with keys from before chats were locked to them.
func (st *store) outdated() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []string
	for _, k := range st.cur.Keys {
		if len(k.Public) == 0 && !slices.Contains(out, k.User) {
			out = append(out, k.User)
		}
	}
	return out
}

// apps lists the names of the apps signed in with a key.
func (st *store) apps(keyID string) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := []string{}
	for _, g := range st.cur.Grants {
		if g.KeyID == keyID && !slices.Contains(out, g.App) {
			out = append(out, g.App)
		}
	}
	return out
}

func (st *store) addKey(user, name string, canSend bool) (Key, string, error) {
	secret := keyPrefix + settings.RandomString(43)
	public, err := publicOf(seedOf(secret))
	if err != nil {
		return Key{}, "", err
	}
	k := Key{ID: settings.NewULID(), User: user, Name: name, Hash: hash(secret), Hint: secret[:8], CanSend: canSend, Created: time.Now().UTC(), Public: public}
	err = st.update(func(s *stateFile) error {
		n := 0
		for _, o := range s.Keys {
			if o.User == user {
				n++
			}
		}
		if n >= maxKeys {
			return fmt.Errorf("you already have %d keys; delete one first", n)
		}
		s.Keys = append(s.Keys, k)
		return nil
	})
	return k, secret, err
}

// deleteKey removes one of user's keys and every app signed in with it.
func (st *store) deleteKey(user, id string) error {
	return st.update(func(s *stateFile) error {
		i := slices.IndexFunc(s.Keys, func(k Key) bool { return k.ID == id && k.User == user })
		if i < 0 {
			return errNoKey
		}
		s.Keys = slices.Delete(s.Keys, i, i+1)
		s.Grants = slices.DeleteFunc(s.Grants, func(g Grant) bool { return g.KeyID == id })
		return nil
	})
}

// deleteUser removes all of a person's keys and the apps signed in with them.
func (st *store) deleteUser(user string) error {
	return st.update(func(s *stateFile) error {
		gone := map[string]bool{}
		s.Keys = slices.DeleteFunc(s.Keys, func(k Key) bool {
			gone[k.ID] = k.User == user
			return k.User == user
		})
		s.Grants = slices.DeleteFunc(s.Grants, func(g Grant) bool { return gone[g.KeyID] })
		return nil
	})
}

// touch notes that a key was used, at most once a minute so reading chats
// doesn't keep writing the file.
func (st *store) touch(id string) {
	if k, ok := st.byID(id); !ok || time.Since(k.LastUsed) < time.Minute {
		return
	}
	_ = st.update(func(s *stateFile) error {
		for i := range s.Keys {
			if s.Keys[i].ID == id {
				s.Keys[i].LastUsed = time.Now().UTC()
			}
		}
		return nil
	})
}

// tokens is a fresh pair for an app.
type tokens struct{ access, refresh string }

// grant is what's kept of t. seed belongs to the API key behind it.
func (t tokens) grant(keyID, app, clientHash string, seed []byte, now time.Time) Grant {
	return Grant{KeyID: keyID, App: app, ClientHash: clientHash, Created: now,
		Access: hash(t.access), AccessUntil: now.Add(accessTTL), AccessSeed: wrapSeed(t.access, seed),
		Refresh: hash(t.refresh), RefreshSeed: wrapSeed(t.refresh, seed)}
}

func newTokens() tokens {
	return tokens{accessPrefix + settings.RandomString(43), refreshPrefix + settings.RandomString(43)}
}

func (st *store) addGrant(keyID, app, clientID string, seed []byte) (tokens, error) {
	t := newTokens()
	now := time.Now().UTC()
	err := st.update(func(s *stateFile) error {
		if !slices.ContainsFunc(s.Keys, func(k Key) bool { return k.ID == keyID }) {
			return errNoKey
		}
		s.Grants = append(s.Grants, t.grant(keyID, app, hash(clientID), seed, now))
		s.trimGrants(keyID)
		return nil
	})
	return t, err
}

// trimGrants drops a key's longest unused grants beyond the limit. Apps
// that reconnect leave their old one behind.
func (s *stateFile) trimGrants(keyID string) {
	for {
		n, oldest := 0, -1
		for i, g := range s.Grants {
			if g.KeyID != keyID {
				continue
			}
			n++
			if oldest < 0 || g.AccessUntil.Before(s.Grants[oldest].AccessUntil) {
				oldest = i
			}
		}
		if n <= maxGrants {
			return
		}
		s.Grants = slices.Delete(s.Grants, oldest, oldest+1)
	}
}

// refresh swaps a refresh token for a new pair.
func (st *store) refresh(token, clientID string) (tokens, error) {
	t := newTokens()
	h, now := hash(token), time.Now().UTC()
	replayed := false
	err := st.update(func(s *stateFile) error {
		for i := range s.Grants {
			g := &s.Grants[i]
			current := g.Refresh == h
			previous := g.PrevRefresh == h && now.Before(g.PrevUntil)
			if g.PrevRefresh == h && !previous && g.ClientHash == hash(clientID) {
				// An old token turning up late may be a stolen copy, so the
				// app has to sign in again.
				keyID := g.KeyID
				s.Grants = slices.DeleteFunc(s.Grants, func(o Grant) bool { return o.KeyID == keyID && o.ClientHash == hash(clientID) })
				replayed = true
				return nil
			}
			if (!current && !previous) || g.ClientHash != hash(clientID) {
				continue
			}
			if previous {
				// Two workers of one app refreshed at once. Nobody knows
				// which answer it will keep, so both work.
				keyID := g.KeyID
				s.Grants = append(s.Grants, t.grant(keyID, g.App, g.ClientHash, unwrapSeed(token, g.PrevSeed), now))
				s.trimGrants(keyID)
				return nil
			}
			next := t.grant(g.KeyID, g.App, g.ClientHash, unwrapSeed(token, g.RefreshSeed), g.Created)
			next.AccessUntil = now.Add(accessTTL)
			next.PrevRefresh, next.PrevSeed, next.PrevUntil = g.Refresh, g.RefreshSeed, now.Add(refreshGrace)
			*g = next
			return nil
		}
		return errBadToken
	})
	if err == nil && replayed {
		return tokens{}, errBadToken
	}
	return t, err
}
