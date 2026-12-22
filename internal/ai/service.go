package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/errordlien/honeycomb/internal/settings"
)

// Backend signs people in to Synapse for AI access.
type Backend interface {
	AISession(ctx context.Context, userID, deviceID string) (string, error)
	EndAISession(ctx context.Context, token string) error
	SynapseURL() string
}

// Service holds everyone's keys and Matrix sessions.
type Service struct {
	settings *settings.Store
	backend  Backend
	dir      string
	store    *store
	public   http.Handler
	oauth    *oauthServer

	mu       sync.Mutex
	accounts map[string]*account
	ops      map[string]*sync.Mutex
	limits   map[string][]time.Time
}

// New opens the AI access data in dir. sign makes a keyed signature with
// Honeycomb's own secret.
func New(st *settings.Store, b Backend, dir string, sign func(string) string) (*Service, error) {
	keys, err := openStore(filepath.Join(dir, "keys.json"))
	if err != nil {
		return nil, err
	}
	s := &Service{settings: st, backend: b, dir: dir, store: keys, accounts: map[string]*account{}, ops: map[string]*sync.Mutex{}, limits: map[string][]time.Time{}}
	s.oauth = &oauthServer{svc: s, sign: sign, codes: map[string]authCode{}}
	s.public = s.newPublicHandler()
	return s, nil
}

// lockUser makes changes to one person's setup happen one at a time.
func (s *Service) lockUser(user string) func() {
	s.mu.Lock()
	m, ok := s.ops[user]
	if !ok {
		m = &sync.Mutex{}
		s.ops[user] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (s *Service) userDir(user string) string {
	h := sha256.Sum256([]byte(user))
	return filepath.Join(s.dir, "users", hex.EncodeToString(h[:16]))
}

// Session is a person's Matrix session for AI access, kept in their folder.
type session struct {
	User      string `json:"user"`
	DeviceID  string `json:"deviceId"`
	Token     string `json:"token"`
	Encrypted bool   `json:"encrypted"`
	// PickleKey protects the message keys in crypto.db, BackupKey opens the
	// person's online key backup so older messages can be read.
	PickleKey string `json:"pickleKey,omitempty"`
	BackupKey []byte `json:"backupKey,omitempty"`
}

func (s *Service) readSession(user string) (session, error) {
	var out session
	data, err := os.ReadFile(filepath.Join(s.userDir(user), "session.json"))
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, err
	}
	if out.User != user {
		return out, errors.New("the stored session belongs to someone else")
	}
	return out, nil
}

func (s *Service) writeSession(sess session) error {
	dir := s.userDir(sess.User)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(sess)
	if err != nil {
		return err
	}
	return settings.WriteFileAtomic(filepath.Join(dir, "session.json"), data, 0o600)
}

// newSession signs user in on a fresh device.
func (s *Service) newSession(ctx context.Context, user string) error {
	device := "HONEYCOMBAI" + strings.ToUpper(hex.EncodeToString([]byte(settings.RandomString(4))))
	token, err := s.backend.AISession(ctx, user, device)
	if err != nil {
		return err
	}
	if err := s.writeSession(session{User: user, DeviceID: device, Token: token}); err != nil {
		_ = s.backend.EndAISession(ctx, token)
		return err
	}
	return nil
}

// endSession signs the device out and deletes its keys. The keys go even if
// signing out fails, so the server can't read encrypted chats any more.
func (s *Service) endSession(ctx context.Context, user string) error {
	s.closeAccount(user)
	sess, readErr := s.readSession(user)
	if err := os.RemoveAll(s.userDir(user)); err != nil {
		return err
	}
	if readErr != nil {
		return nil
	}
	if err := s.backend.EndAISession(ctx, sess.Token); err != nil {
		return fmt.Errorf("the message keys are deleted, but signing out failed. Sign the \"Honeycomb AI access\" device out yourself: %w", err)
	}
	return nil
}

func (s *Service) closeAccount(user string) {
	s.mu.Lock()
	a := s.accounts[user]
	delete(s.accounts, user)
	s.mu.Unlock()
	if a != nil {
		a.close()
	}
}

// account returns user's live session, opening it if needed.
func (s *Service) account(ctx context.Context, user string) (*account, error) {
	s.mu.Lock()
	a := s.accounts[user]
	s.mu.Unlock()
	if a != nil {
		return a, nil
	}
	defer s.lockUser(user)()
	return s.openAccount(ctx, user)
}

// openAccount is account for callers that hold the user's lock.
func (s *Service) openAccount(ctx context.Context, user string) (*account, error) {
	s.mu.Lock()
	a := s.accounts[user]
	s.mu.Unlock()
	if a != nil {
		return a, nil
	}
	sess, err := s.readSession(user)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNotConnected
	} else if err != nil {
		return nil, err
	}
	a, err = newAccount(sess, s.backend.SynapseURL())
	if err != nil {
		return nil, err
	}
	if sess.Encrypted {
		if err := a.openCrypto(ctx, filepath.Join(s.userDir(user), "crypto.db")); err != nil {
			a.close()
			return nil, err
		}
		a.startSync()
	}
	s.mu.Lock()
	s.accounts[user] = a
	s.mu.Unlock()
	return a, nil
}

var errNotConnected = errors.New("AI access isn't connected to your Matrix account. Open My account in Honeycomb and press Reconnect")

// Refresh opens or closes sessions to match the settings. Encrypted ones
// stay open so message keys keep arriving.
func (s *Service) Refresh(ctx context.Context) {
	if st := s.settings.Get(); !st.AI.Enabled || !st.SetupComplete {
		s.mu.Lock()
		var users []string
		for u := range s.accounts {
			users = append(users, u)
		}
		s.mu.Unlock()
		for _, u := range users {
			unlock := s.lockUser(u)
			s.closeAccount(u)
			unlock()
		}
		return
	}
	for _, u := range s.Users() {
		if sess, err := s.readSession(u); err != nil || !sess.Encrypted {
			continue
		}
		if _, err := s.account(ctx, u); err != nil {
			log.Printf("AI access for %s: %v", u, err)
		}
	}
}

// Run keeps sessions open until ctx ends. Synapse may still be starting, so
// it keeps trying.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		s.Refresh(ctx)
		select {
		case <-ctx.Done():
			s.mu.Lock()
			all := s.accounts
			s.accounts = map[string]*account{}
			s.mu.Unlock()
			for _, a := range all {
				a.close()
			}
			return
		case <-t.C:
		}
	}
}

// Users is everyone with an API key.
func (s *Service) Users() []string {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, k := range s.store.cur.Keys {
		if !seen[k.User] {
			seen[k.User] = true
			out = append(out, k.User)
		}
	}
	return out
}

// Counts is how many people and keys there are, for the admin page.
func (s *Service) Counts() (people, keys int) {
	people = len(s.Users())
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	return people, len(s.store.cur.Keys)
}

// --- What the My account page does --------------------------------------------

// KeyInfo is a key as its owner sees it.
type KeyInfo struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Hint     string     `json:"hint"`
	CanSend  bool       `json:"canSend"`
	Created  time.Time  `json:"created"`
	LastUsed *time.Time `json:"lastUsed"`
	Apps     []string   `json:"apps"`
}

// Status is the AI access card on My account.
type Status struct {
	Enabled bool      `json:"enabled"`
	URL     string    `json:"url"`
	Keys    []KeyInfo `json:"keys"`
	// Connected is false when the Matrix session ended, for example
	// because someone signed the device out.
	Connected bool `json:"connected"`
	// Encrypted means encrypted chats can be read.
	Encrypted bool `json:"encrypted"`
	// History means the key backup is open, so older messages can be read.
	History bool `json:"history"`
	// Outdated means the person reset their encryption or key backup since,
	// so their recovery key is needed again.
	Outdated bool `json:"outdated"`
	// Ended means the session can't come back without Reconnect. Other
	// problems pass on their own.
	Ended   bool   `json:"ended"`
	Problem string `json:"problem,omitempty"`
}

// MCPURL is the address people give their assistant.
func MCPURL(st settings.Settings) string {
	if st.AI.Host() == "" {
		return ""
	}
	return "https://" + st.AI.Host() + "/mcp"
}

func (s *Service) Status(ctx context.Context, user string) Status {
	st := s.settings.Get()
	out := Status{Enabled: st.AI.Enabled, URL: MCPURL(st), Keys: []KeyInfo{}}
	for _, k := range s.store.keysOf(user) {
		info := KeyInfo{ID: k.ID, Name: k.Name, Hint: k.Hint, CanSend: k.CanSend, Created: k.Created, Apps: s.store.apps(k.ID)}
		if !k.LastUsed.IsZero() {
			info.LastUsed = &k.LastUsed
		}
		out.Keys = append(out.Keys, info)
	}
	if !out.Enabled || len(out.Keys) == 0 {
		return out
	}
	a, err := s.account(ctx, user)
	if err != nil {
		out.Ended = true
	} else if err = a.check(ctx); signedOut(err) {
		out.Ended = true
	}
	if err != nil {
		out.Problem = friendly(err).Error()
		return out
	}
	out.Connected, out.Encrypted, out.History = true, a.sess.Encrypted, len(a.sess.BackupKey) > 0
	if out.Encrypted {
		if verified, history, err := a.current(ctx); err == nil {
			// A backup this session can't open counts as outdated only if
			// it had opened one before.
			out.Outdated = !verified || (out.History && !history)
			out.History = history
		}
	}
	return out
}

func (s *Service) requireOn() error {
	if !s.settings.Get().AI.Enabled {
		return errors.New("AI access is turned off on this server")
	}
	return nil
}

// CreateKey makes a key and, for the first one, the Matrix session it uses.
// The secret is returned once and never stored.
func (s *Service) CreateKey(ctx context.Context, user, name string, canSend bool) (string, error) {
	if err := s.requireOn(); err != nil {
		return "", err
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 60 {
		return "", errors.New("give the key a name of up to 60 characters, like the assistant you'll use it with")
	}
	defer s.lockUser(user)()
	if _, err := s.readSession(user); errors.Is(err, os.ErrNotExist) {
		if err := s.newSession(ctx, user); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	_, secret, err := s.store.addKey(user, name, canSend)
	return secret, err
}

// DeleteKey ends a key at once. Deleting the last one also signs the Matrix
// session out and deletes its message keys.
func (s *Service) DeleteKey(ctx context.Context, user, id string) error {
	defer s.lockUser(user)()
	if err := s.store.deleteKey(user, id); err != nil {
		return err
	}
	if len(s.store.keysOf(user)) == 0 {
		return s.endSession(ctx, user)
	}
	return nil
}

// Reconnect replaces a session that ended. Encrypted chats need the
// recovery key again afterwards.
func (s *Service) Reconnect(ctx context.Context, user string) error {
	if err := s.requireOn(); err != nil {
		return err
	}
	if len(s.store.keysOf(user)) == 0 {
		return errors.New("make an API key first")
	}
	defer s.lockUser(user)()
	// Replacing a session deletes its message keys, so only do it when the
	// old one is really gone and not while the server is restarting.
	if a, err := s.openAccount(ctx, user); err == nil {
		if err := a.check(ctx); err == nil {
			return nil
		} else if !signedOut(err) {
			return fmt.Errorf("the Matrix server isn't answering right now, so nothing was changed: %w", friendly(err))
		}
	}
	if err := s.endSession(ctx, user); err != nil {
		return err
	}
	return s.newSession(ctx, user)
}

// Forget deletes all of a person's keys and their session, for when their
// account is deactivated.
func (s *Service) Forget(ctx context.Context, user string) error {
	defer s.lockUser(user)()
	if err := s.store.deleteUser(user); err != nil {
		return err
	}
	return s.endSession(ctx, user)
}

// EnableEncryption uses the person's recovery key, once, to verify the AI
// session's device and open their key backup. The recovery key isn't kept.
// It can be given again after the person reset their encryption.
func (s *Service) EnableEncryption(ctx context.Context, user, recoveryKey string) error {
	if err := s.requireOn(); err != nil {
		return err
	}
	if len(s.store.keysOf(user)) == 0 {
		return errors.New("make an API key first")
	}
	defer s.lockUser(user)()
	sess, err := s.readSession(user)
	if errors.Is(err, os.ErrNotExist) {
		return errNotConnected
	} else if err != nil {
		return err
	}
	s.closeAccount(user)
	db := filepath.Join(s.userDir(user), "crypto.db")
	again := sess.Encrypted
	if !again {
		removeDB(db) // left by an attempt that failed early
		sess.PickleKey = settings.RandomString(43)
	}
	a, err := newAccount(sess, s.backend.SynapseURL())
	if err != nil {
		return err
	}
	backup, published, err := a.verify(ctx, db, recoveryKey)
	a.close()
	if err == nil {
		sess.Encrypted, sess.BackupKey = true, backup
		err = s.writeSession(sess)
	}
	if err != nil && again {
		// What worked before still does.
		_, _ = s.openAccount(ctx, user)
		return friendly(err)
	}
	if err != nil {
		removeDB(db)
		if published {
			// An unverified device with keys makes other people's apps warn,
			// or refuse to send, so it doesn't stay.
			if e := s.endSession(ctx, user); e == nil {
				_ = s.newSession(ctx, user)
			}
		}
		return friendly(err)
	}
	_, err = s.openAccount(ctx, user)
	return err
}

func removeDB(path string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
}

// allow limits how fast a person's assistants can send, so an assistant in a loop can't
// flood someone's contacts.
func (s *Service) allow(user string) bool {
	const perMinute = 20
	s.mu.Lock()
	defer s.mu.Unlock()
	recent := s.limits[user][:0]
	for _, t := range s.limits[user] {
		if time.Since(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	ok := len(recent) < perMinute
	if ok {
		recent = append(recent, time.Now())
	}
	s.limits[user] = recent
	return ok
}
