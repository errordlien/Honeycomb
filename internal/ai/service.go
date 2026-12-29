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

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/settings"
	"maunium.net/go/mautrix/crypto/backup"
)

// Backend signs people in to Synapse for AI access.
type Backend interface {
	AISession(ctx context.Context, userID, deviceID string) (string, error)
	EndAISession(ctx context.Context, token string) error
	SynapseURL() string
}

// Service holds everyone's keys and Matrix sessions.
type Service struct {
	// Audit records what assistants did. Set it before use.
	Audit *audit.Log

	settings *settings.Store
	backend  Backend
	dir      string
	store    *store
	public   http.Handler
	oauth    *oauthServer

	mu       sync.Mutex
	accounts map[string]*account // people whose encrypted chats are open now
	pending  map[string]*approval
	trying   map[string]bool // devices being set up, see newDevice
	ops      map[string]*sync.Mutex
	limits   map[string][]time.Time
	stuck    map[string]error // why a key didn't open the chats, by key ID
}

// New opens the AI access data in dir. sign makes a keyed signature with
// Honeycomb's own secret.
func New(st *settings.Store, b Backend, dir string, sign func(string) string) (*Service, error) {
	keys, err := openStore(filepath.Join(dir, "keys.json"))
	if err != nil {
		return nil, err
	}
	s := &Service{settings: st, backend: b, dir: dir, store: keys, accounts: map[string]*account{}, pending: map[string]*approval{}, trying: map[string]bool{}, ops: map[string]*sync.Mutex{}, limits: map[string][]time.Time{}, stuck: map[string]error{}}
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

// session is a person's Matrix session for AI access, kept in their folder.
type session struct {
	User     string `json:"user"`
	DeviceID string `json:"deviceId"`
	Token    string `json:"token"`
	// Locked holds the chat keys once for each API key that may read
	// encrypted chats, by key ID. Only that API key opens it (see lock.go).
	Locked map[string][]byte `json:"locked,omitempty"`
	// BackupPublic tells which key backup was opened, or "" for none.
	BackupPublic string `json:"backupPublic,omitempty"`

	// chatKeys are here only while a request has them unlocked.
	chatKeys `json:"-"`
}

func (s *Service) cryptoPath(user, device string) string {
	return filepath.Join(s.userDir(user), "crypto-"+device+".db")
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

// signIn gives user a fresh device that nothing uses yet.
func (s *Service) signIn(ctx context.Context, user string) (session, error) {
	device := "HONEYCOMBAI" + strings.ToUpper(hex.EncodeToString([]byte(settings.RandomString(4))))
	token, err := s.backend.AISession(ctx, user, device)
	return session{User: user, DeviceID: device, Token: token}, err
}

// newSession signs user in, without access to encrypted chats.
func (s *Service) newSession(ctx context.Context, user string) error {
	sess, err := s.signIn(ctx, user)
	if err != nil {
		return err
	}
	if err := s.writeSession(sess); err != nil {
		_ = s.backend.EndAISession(ctx, sess.Token)
		return err
	}
	return nil
}

// endSession signs the device out and deletes its keys. Signing out can
// happen later if the server doesn't answer now.
func (s *Service) endSession(ctx context.Context, user string) error {
	s.dropApproval(user)
	s.closeAccount(user)
	sess, readErr := s.readSession(user)
	if err := os.RemoveAll(s.userDir(user)); err != nil {
		return err
	}
	if readErr == nil {
		s.signOut(ctx, sess)
	}
	return nil
}

// closeAccount locks user's encrypted chats again.
func (s *Service) closeAccount(user string) {
	s.closeIf(user, func(*account) bool { return true })
}

func (s *Service) closeIf(user string, when func(*account) bool) {
	s.mu.Lock()
	a := s.accounts[user]
	if a == nil || !when(a) {
		s.mu.Unlock()
		return
	}
	delete(s.accounts, user) // so no request can start using it
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { a.using.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		// Some request is stuck; it gets an error instead.
	}
	a.close()
}

// idleAfter is how long encrypted chats stay open after the last request.
const idleAfter = 15 * time.Minute

// account returns the session of the key's owner. Encrypted chats are open
// in it only if they're unlocked for this key and the request brought it.
// Callers call release when they're done with it.
func (s *Service) account(ctx context.Context, k Key) (a *account, release func(), err error) {
	if a := s.opened(k); a != nil {
		return a, a.using.Done, nil
	}
	defer s.lockUser(k.User)()
	if a := s.opened(k); a != nil {
		return a, a.using.Done, nil
	}
	sess, err := s.readSession(k.User)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, errNotConnected
	} else if err != nil {
		return nil, nil, err
	}
	locked := sess.Locked[k.ID]
	var why error // the key should open the chats but doesn't
	if locked != nil {
		if sess.chatKeys, err = unlock(k.seed, locked, sess.User, sess.DeviceID); err != nil {
			log.Printf("AI access for %s with the key %q: %v", k.User, k.Name, err)
			locked = nil
			// The rest still works, so say it where the person and the
			// assistant see it.
			why = errKeyStuck
			if errors.Is(err, errNoSeed) {
				why = errSignInAgain
			}
		}
		s.setStuck(k.ID, why)
	}
	a, err = newAccount(sess, s.backend.SynapseURL())
	if err != nil {
		return a, func() {}, err
	}
	if locked == nil {
		if why != nil {
			a.shut = why
		}
		return a, func() {}, nil
	}
	s.closeAccount(k.User)
	if err := a.openCrypto(ctx, s.cryptoPath(k.User, sess.DeviceID)); err != nil {
		a.close()
		return nil, nil, err
	}
	a.startSync(nil)
	a.catchUp(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	a.used = time.Now()
	a.using.Add(1)
	s.accounts[k.User] = a
	return a, a.using.Done, nil
}

// setStuck notes why a key doesn't open encrypted chats, or that it does (nil).
func (s *Service) setStuck(keyID string, why error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if why == nil {
		delete(s.stuck, keyID)
	} else {
		s.stuck[keyID] = why
	}
}

func (s *Service) stuckKey(keyID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stuck[keyID]
}

// opened returns the owner's session if encrypted chats are open in it and
// this key may use them. The caller has to release it.
func (s *Service) opened(k Key) *account {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.accounts[k.User]
	if a == nil || k.seed == nil || a.sess.Locked[k.ID] == nil {
		return nil
	}
	a.used = time.Now()
	a.using.Add(1)
	return a
}

// owner returns user's session for their My account page. It never opens
// encrypted chats.
func (s *Service) owner(user string) (*account, error) {
	sess, err := s.readSession(user)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNotConnected
	} else if err != nil {
		return nil, err
	}
	return newAccount(sess, s.backend.SynapseURL())
}

var errNotConnected = errors.New("AI access isn't connected to your Matrix account. Open My account in Honeycomb and press Reconnect")

// Refresh closes encrypted chats nobody has used for a while, and all of them
// when AI access is off.
func (s *Service) Refresh(ctx context.Context) {
	st := s.settings.Get()
	off := !st.AI.Enabled || !st.SetupComplete
	s.mu.Lock()
	var idle []string
	for u, a := range s.accounts {
		if off || time.Since(a.used) > idleAfter {
			idle = append(idle, u)
		}
	}
	var pending []string
	for u := range s.pending {
		pending = append(pending, u)
	}
	s.mu.Unlock()
	for _, u := range idle {
		unlock := s.lockUser(u)
		// A request may have come in since.
		s.closeIf(u, func(a *account) bool { return off || time.Since(a.used) > idleAfter })
		unlock()
	}
	s.oauth.dropExpired()
	if off {
		for _, u := range pending {
			s.dropApproval(u)
		}
	}
	if !st.SetupComplete {
		return
	}
	s.sweep(ctx)
	// Keys from before chats were locked can't unlock anything, and their
	// sessions hold message keys in the open.
	for _, u := range s.store.outdated() {
		log.Printf("AI access for %s: its keys are from an older version, so they were deleted", u)
		if err := s.Forget(ctx, u); err != nil {
			log.Printf("AI access for %s: %v", u, err)
		}
	}
}

// Run looks after open sessions until ctx ends.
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
			var pending []string
			for u := range s.pending {
				pending = append(pending, u)
			}
			s.mu.Unlock()
			for _, u := range pending {
				s.dropApproval(u)
			}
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
	// Encrypted means the key opens encrypted chats.
	Encrypted bool `json:"encrypted"`
	// Problem is why encrypted chats didn't open with the key last time.
	Problem string `json:"problem,omitempty"`
}

// Status is the AI access card on My account.
type Status struct {
	Enabled bool      `json:"enabled"`
	URL     string    `json:"url"`
	Keys    []KeyInfo `json:"keys"`
	// Connected is false when the Matrix session ended, for example
	// because someone signed the device out.
	Connected bool `json:"connected"`
	// Encrypted means some key can open encrypted chats.
	Encrypted bool `json:"encrypted"`
	// History means those keys open the key backup too, for older messages.
	History bool `json:"history"`
	// Outdated means the person reset their encryption or key backup since,
	// so their recovery key is needed again.
	Outdated bool `json:"outdated"`
	// Ended means the session can't come back without Reconnect. Other
	// problems pass on their own.
	Ended   bool   `json:"ended"`
	Problem string `json:"problem,omitempty"`
	// Approval is a request to another device that's under way or just ended.
	Approval *Approval `json:"approval,omitempty"`
}

func (s *Service) Status(ctx context.Context, user string) Status {
	st := s.settings.Get()
	out := Status{Enabled: st.AI.Enabled, URL: st.AI.MCPURL(), Keys: []KeyInfo{}, Approval: s.approvalOf(user)}
	sess, _ := s.readSession(user)
	anyOpen := false
	for _, k := range s.store.keysOf(user) {
		info := KeyInfo{ID: k.ID, Name: k.Name, Hint: k.Hint, CanSend: k.CanSend, Created: k.Created, Apps: s.store.apps(k.ID), Encrypted: sess.Locked[k.ID] != nil}
		if !k.LastUsed.IsZero() {
			info.LastUsed = &k.LastUsed
		}
		if why := s.stuckKey(k.ID); why != nil && info.Encrypted {
			info.Problem = why.Error()
			// Approving again fixes a stuck key, so offer that like for a new one.
			info.Encrypted = !errors.Is(why, errKeyStuck)
		}
		anyOpen = anyOpen || info.Encrypted
		out.Keys = append(out.Keys, info)
	}
	if !out.Enabled || len(out.Keys) == 0 {
		return out
	}
	a, err := s.owner(user)
	if err != nil {
		out.Ended = true
	} else if err = a.check(ctx); signedOut(err) {
		out.Ended = true
	}
	if err != nil {
		out.Problem = friendly(err).Error()
		return out
	}
	out.Connected, out.Encrypted, out.History = true, anyOpen, a.sess.BackupPublic != ""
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
	s.setStuck(id, nil)
	if len(s.store.keysOf(user)) == 0 {
		return s.endSession(ctx, user)
	}
	s.closeAccount(user)
	sess, err := s.readSession(user)
	if err != nil || sess.Locked[id] == nil {
		return nil
	}
	delete(sess.Locked, id)
	return s.writeSession(sess)
}

// Reconnect replaces a session that ended. Encrypted chats have to be opened
// again afterwards.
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
	if a, err := s.owner(user); err == nil {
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

// EnableEncryption uses the person's recovery key, once, to open encrypted
// chats for the API keys they have now. The recovery key isn't kept. It can
// be given again for newer keys, or after the person reset their encryption.
func (s *Service) EnableEncryption(ctx context.Context, user, recoveryKey string) error {
	if err := s.canOpen(user); err != nil {
		return err
	}
	defer s.lockUser(user)()
	s.dropApproval(user)
	// Catch typing mistakes before anything changes.
	a, err := s.owner(user)
	if err != nil {
		return err
	}
	if _, err := a.checkRecoveryKey(ctx, recoveryKey); err != nil {
		return friendly(err)
	}
	if a, err = s.newDevice(ctx, user); err != nil {
		return friendly(err)
	}
	backupKey, err := a.verify(ctx, recoveryKey)
	if err == nil {
		err = s.adopt(ctx, a, backupKey)
	}
	if err != nil {
		s.discard(a)
		return friendly(err)
	}
	return nil
}

func (s *Service) canOpen(user string) error {
	if err := s.requireOn(); err != nil {
		return err
	}
	if len(s.store.keysOf(user)) == 0 {
		return errors.New("make an API key first")
	}
	return nil
}

// newDevice signs user in on a fresh device with an empty message key store.
// Until adopt, the person's session stays as it was. Opening encrypted chats
// always takes a new device, as nothing here opens the old one's keys.
func (s *Service) newDevice(ctx context.Context, user string) (*account, error) {
	sess, err := s.signIn(ctx, user)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.trying[sess.DeviceID] = true
	s.mu.Unlock()
	sess.PickleKey = settings.RandomString(43)
	a, err := newAccount(sess, s.backend.SynapseURL())
	if err == nil {
		err = os.MkdirAll(s.userDir(user), 0o700)
	}
	if err == nil {
		// So the device can still be signed out if Honeycomb stops halfway.
		err = s.noteSignOut(sess)
	}
	if err == nil {
		err = a.loadCrypto(ctx, s.cryptoPath(user, sess.DeviceID))
	}
	if err != nil {
		if a == nil {
			a = &account{sess: sess}
		}
		s.discard(a)
		return nil, err
	}
	return a, nil
}

// discard gets rid of a device that wasn't adopted. An unverified device with
// keys makes other people's apps warn, or refuse to send, so it can't stay.
func (s *Service) discard(a *account) {
	a.close()
	removeDB(s.cryptoPath(a.sess.User, a.sess.DeviceID))
	s.signOut(context.Background(), a.sess)
	s.settled(a.sess)
}

// settled ends the setup of a device.
func (s *Service) settled(sess session) {
	s.mu.Lock()
	delete(s.trying, sess.DeviceID)
	s.mu.Unlock()
}

func (s *Service) signOutPath(device string) string {
	return filepath.Join(s.dir, "signout", device+".json")
}

// noteSignOut keeps a device's token until it's signed out, so that no
// device is left behind on someone's account.
func (s *Service) noteSignOut(sess session) error {
	data, err := json.Marshal(session{User: sess.User, DeviceID: sess.DeviceID, Token: sess.Token})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "signout"), 0o700); err != nil {
		return err
	}
	return settings.WriteFileAtomic(s.signOutPath(sess.DeviceID), data, 0o600)
}

// signOut signs a device out that isn't in use any more. If the server
// doesn't answer, Refresh tries again.
func (s *Service) signOut(ctx context.Context, sess session) {
	if err := s.noteSignOut(sess); err != nil {
		log.Printf("AI access for %s: %v", sess.User, err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := s.backend.EndAISession(ctx, sess.Token); err != nil {
		log.Printf("AI access for %s: signing the device %s out, will try again: %v", sess.User, sess.DeviceID, err)
		return
	}
	os.Remove(s.signOutPath(sess.DeviceID))
}

// sweep signs out what's left to sign out: devices the server didn't answer
// for, and ones whose setup was cut off.
func (s *Service) sweep(ctx context.Context) {
	files, _ := filepath.Glob(s.signOutPath("*"))
	for _, f := range files {
		var sess session
		data, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(data, &sess) != nil {
			continue
		}
		s.mu.Lock()
		busy := s.trying[sess.DeviceID]
		s.mu.Unlock()
		if busy {
			continue
		}
		unlock := s.lockUser(sess.User)
		if cur, err := s.readSession(sess.User); err == nil && cur.DeviceID == sess.DeviceID {
			os.Remove(f) // its setup did finish
		} else {
			removeDB(s.cryptoPath(sess.User, sess.DeviceID))
			s.signOut(ctx, sess)
		}
		unlock()
	}
}

// adopt makes a verified device the person's session and locks its chat keys
// to each of their API keys. Callers hold the user's lock. The account is
// closed afterwards: the next request with a key opens it.
func (s *Service) adopt(ctx context.Context, a *account, backupKey []byte) error {
	sess := a.sess
	sess.BackupKey, sess.BackupPublic, sess.Locked = backupKey, "", map[string][]byte{}
	if len(backupKey) > 0 {
		key, err := backup.MegolmBackupKeyFromBytes(backupKey)
		if err != nil {
			return err
		}
		sess.BackupPublic = backupPublic(key)
	}
	keys := s.store.keysOf(sess.User)
	if len(keys) == 0 {
		return errors.New("make an API key first")
	}
	for _, k := range keys {
		locked, err := sess.lock(k.Public, sess.User, sess.DeviceID)
		if err != nil {
			return err
		}
		sess.Locked[k.ID] = locked
	}
	old, oldErr := s.readSession(sess.User)
	a.close()
	if err := s.writeSession(sess); err != nil {
		return err
	}
	for _, k := range keys {
		s.setStuck(k.ID, nil)
	}
	os.Remove(s.signOutPath(sess.DeviceID))
	s.settled(sess)
	s.closeAccount(sess.User)
	if oldErr == nil {
		removeDB(s.cryptoPath(old.User, old.DeviceID))
		s.signOut(ctx, old)
	}
	return nil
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
