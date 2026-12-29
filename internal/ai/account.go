package ai

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/crypto/backup"
	"maunium.net/go/mautrix/crypto/signatures"
	"maunium.net/go/mautrix/crypto/ssss"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
	_ "modernc.org/sqlite" // pure Go, so the image stays static
)

// account is one person's live Matrix session.
type account struct {
	sess session
	cli  *mautrix.Client

	// Set only when encrypted chats are on.
	db     *dbutil.Database
	store  *crypto.SQLCryptoStore
	mach   *crypto.OlmMachine
	rooms  *roomState
	backup *backup.MegolmBackupKey
	// shut is what to say about encrypted chats while they aren't open.
	shut error

	cancel context.CancelFunc
	synced sync.WaitGroup
	// caught is closed once the message keys that waited on the server
	// have come in.
	caught chan struct{}
	used   time.Time      // guarded by Service.mu
	using  sync.WaitGroup // requests at work; they join under Service.mu

	sendMu sync.Mutex

	mu            sync.Mutex
	backupVersion id.KeyBackupVersion
	missing       map[id.SessionID]time.Time
}

func newAccount(sess session, homeserver string) (*account, error) {
	cli, err := mautrix.NewClient(homeserver, id.UserID(sess.User), sess.Token)
	if err != nil {
		return nil, err
	}
	cli.DeviceID = id.DeviceID(sess.DeviceID)
	cli.SyncPresence = event.PresenceOffline
	return &account{sess: sess, cli: cli, shut: errEncryptedOff, missing: map[id.SessionID]time.Time{}, caught: make(chan struct{})}, nil
}

func (a *account) close() {
	if a.cancel != nil {
		a.cancel()
		a.synced.Wait()
		a.cancel = nil
	}
	if a.db != nil {
		a.db.Close()
		a.db = nil
	}
}

// check makes sure the session still works and is still this person's.
func (a *account) check(ctx context.Context) error {
	who, err := a.cli.Whoami(ctx)
	if err != nil {
		return err
	}
	if who.UserID != a.cli.UserID {
		return errWrongAccount
	}
	return nil
}

var errWrongAccount = errors.New("the session belongs to another account")

// signedOut reports whether err means the session is gone for good, and not
// that the server is only out of reach for now.
func signedOut(err error) bool {
	return errors.Is(err, mautrix.MUnknownToken) || errors.Is(err, errWrongAccount)
}

// ownKeys asks the server for the person's signing keys and this device's
// keys. It skips the local cache, which can predate an encryption reset.
func (a *account) ownKeys(ctx context.Context) (master, selfSigning id.Ed25519, device *mautrix.DeviceKeys, err error) {
	resp, err := a.cli.QueryKeys(ctx, &mautrix.ReqQueryKeys{DeviceKeys: mautrix.DeviceKeysRequest{a.cli.UserID: {}}})
	if err != nil {
		return "", "", nil, err
	}
	if k, ok := resp.MasterKeys[a.cli.UserID]; ok {
		master = k.FirstKey()
	}
	if k, ok := resp.SelfSigningKeys[a.cli.UserID]; ok {
		selfSigning = k.FirstKey()
	}
	if d, ok := resp.DeviceKeys[a.cli.UserID][a.cli.DeviceID]; ok {
		device = &d
	}
	return master, selfSigning, device, nil
}

// current reports whether the person's encryption still matches what their
// recovery key opened here: the device is verified, and the key backup (if
// they keep one) is one this session can read.
func (a *account) current(ctx context.Context) (verified, history bool, err error) {
	_, selfSigning, device, err := a.ownKeys(ctx)
	if err != nil {
		return false, false, err
	}
	if device != nil && selfSigning != "" {
		verified, _ = signatures.VerifySignatureJSON(device, a.cli.UserID, selfSigning.String(), selfSigning)
	}
	v, err := a.cli.GetKeyBackupLatestVersion(ctx)
	if errors.Is(err, mautrix.MNotFound) {
		return verified, false, nil
	} else if err != nil {
		return false, false, err
	}
	return verified, a.sess.BackupPublic != "" && a.sess.BackupPublic == trimmed(v.AuthData.PublicKey), nil
}

func trimmed(k id.Ed25519) string { return strings.TrimRight(k.String(), "=") }

func backupPublic(k *backup.MegolmBackupKey) string {
	return base64.RawStdEncoding.EncodeToString(k.PublicKey().Bytes())
}

// loadCrypto opens the message key store without telling the server anything.
func (a *account) loadCrypto(ctx context.Context, path string) error {
	raw, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+
		"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_txlock=immediate")
	if err != nil {
		return err
	}
	a.db, err = dbutil.NewWithDB(raw, "sqlite")
	if err != nil {
		raw.Close()
		return err
	}
	a.store = crypto.NewSQLCryptoStore(a.db, dbutil.NoopLogger, "", a.cli.DeviceID, []byte(a.sess.PickleKey))
	if err := a.store.DB.Upgrade(ctx); err != nil {
		return fmt.Errorf("opening the message key store: %w", err)
	}
	a.rooms = &roomState{enc: map[id.RoomID]*event.EncryptionEventContent{}}
	a.mach = crypto.NewOlmMachine(a.cli, nil, a.store, a.rooms)
	// Nobody else's key requests get answered from here.
	a.mach.AllowKeyShare = func(context.Context, *id.Device, event.RequestedKeyInfo) *crypto.KeyShareRejection {
		return &crypto.KeyShareRejectNoResponse
	}
	a.cli.Store = a.store
	return a.mach.Load(ctx)
}

func (a *account) openCrypto(ctx context.Context, path string) error {
	if err := a.loadCrypto(ctx, path); err != nil {
		return err
	}
	if len(a.sess.BackupKey) > 0 {
		key, err := backup.MegolmBackupKeyFromBytes(a.sess.BackupKey)
		if err != nil {
			return err
		}
		a.backup = key
	}
	if err := a.shareFallback(ctx); err != nil {
		log.Printf("AI access for %s: publishing a fallback key: %v", a.sess.User, err)
	}
	return nil
}

// shareFallback publishes a key other devices can use once the one-time keys
// have run out. Those are only topped up while chats are open, and without a
// key nobody could send this device their message keys. mautrix-go makes
// these keys but doesn't publish them. Call it before the sync starts.
func (a *account) shareFallback(ctx context.Context) error {
	acc := a.mach.GetAccount()
	olm, ok := acc.Internal.(interface {
		GenFallbackKey() error
		FallbackKeyUnpublished() map[string]id.Curve25519
		MarkKeysAsPublished()
	})
	if !ok {
		return errors.New("the crypto library has no fallback keys")
	}
	if err := olm.GenFallbackKey(); err != nil {
		return err
	}
	keys := map[id.KeyID]*mautrix.OneTimeKey{}
	for keyID, pub := range olm.FallbackKeyUnpublished() {
		k := &mautrix.OneTimeKey{Key: pub, Fallback: ptr(true), IsSigned: true}
		sig, err := acc.SignJSON(k)
		if err != nil {
			return err
		}
		k.Signatures = signatures.NewSingleSignature(a.cli.UserID, id.KeyAlgorithmEd25519, a.cli.DeviceID.String(), sig)
		keys[id.NewKeyID(id.KeyAlgorithmSignedCurve25519, keyID)] = k
	}
	// Saved first, so a key others may use is never lost.
	if err := a.store.PutAccount(ctx, acc); err != nil {
		return err
	}
	if _, err := a.cli.MakeRequest(ctx, "POST", a.cli.BuildClientURL("v3", "keys", "upload"), map[string]any{"fallback_keys": keys}, nil); err != nil {
		return err
	}
	olm.MarkKeysAsPublished()
	return a.store.PutAccount(ctx, acc)
}

// checkRecoveryKey opens the person's secret storage with their recovery key.
func (a *account) checkRecoveryKey(ctx context.Context, recoveryKey string) (*ssss.Key, error) {
	keyID, meta, err := ssss.NewSSSSMachine(a.cli).GetDefaultKeyData(ctx)
	if errors.Is(err, ssss.ErrNoDefaultKeyID) || errors.Is(err, mautrix.MNotFound) {
		return nil, errors.New("your account has no recovery key yet. Set one up in Nectar under Settings, Encryption, then come back")
	} else if err != nil {
		return nil, err
	}
	key, err := meta.VerifyRecoveryKey(keyID, recoveryKey)
	if err != nil && !errors.Is(err, ssss.ErrUnverifiableKey) {
		return nil, errors.New("that isn't your recovery key. It's the long code you saved when you set up encryption, not your password")
	}
	return key, nil
}

// verify sets the device up for encryption with the person's recovery key
// and returns the key to their online key backup, if they have one.
func (a *account) verify(ctx context.Context, recoveryKey string) (backupKey []byte, err error) {
	key, err := a.checkRecoveryKey(ctx, recoveryKey)
	if err != nil {
		return nil, err
	}
	if err := a.mach.FetchCrossSigningKeysFromSSSS(ctx, key); err != nil {
		return nil, fmt.Errorf("the recovery key didn't open your account's signing keys: %w", err)
	}
	// The private signing keys are only needed for the one signature below.
	defer func() { a.mach.CrossSigningKeys = nil }()
	master, selfSigning, _, err := a.ownKeys(ctx)
	if err != nil {
		return nil, err
	}
	if ours := a.mach.CrossSigningKeys.PublicKeys(); master != ours.MasterKey || selfSigning != ours.SelfSigningKey {
		return nil, errors.New("the recovery key is for an older encryption identity. Use the one from your latest reset")
	}
	backupKey, err = a.fetchBackupKey(ctx, key)
	if err != nil {
		return nil, err
	}
	if err := a.mach.ShareKeys(ctx, -1); err != nil {
		return nil, fmt.Errorf("publishing the device's keys: %w", err)
	}
	if err := a.shareFallback(ctx); err != nil {
		return nil, fmt.Errorf("publishing the device's keys: %w", err)
	}
	if err := a.mach.SignOwnDevice(ctx, a.mach.OwnIdentity()); err != nil {
		return nil, fmt.Errorf("verifying the device: %w", err)
	}
	return backupKey, nil
}

// fetchBackupKey returns the key to the online key backup, or nil when the
// account doesn't keep one.
func (a *account) fetchBackupKey(ctx context.Context, key *ssss.Key) ([]byte, error) {
	name := event.AccountDataMegolmBackupKey.Type
	var enc ssss.EncryptedAccountDataEventContent
	err := a.cli.GetAccountData(ctx, name, &enc)
	if errors.Is(err, mautrix.MNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	raw, err := enc.Decrypt(name, key)
	if err != nil {
		// A leftover from an older recovery key; new messages still work.
		return nil, nil
	}
	if _, err := backup.MegolmBackupKeyFromBytes(raw); err != nil {
		return nil, nil
	}
	return raw, nil
}

// startSync receives message keys from other devices as they're made. It
// asks for no rooms at all, so it costs Synapse next to nothing. setup can
// add more handlers.
func (a *account) startSync(setup func()) {
	syncer := mautrix.NewDefaultSyncer()
	none := &mautrix.FilterPart{NotTypes: []event.Type{{Type: "*"}}}
	// Synapse refuses wildcards for rooms, and an empty list means all of
	// them, so ask for one that doesn't exist.
	syncer.FilterJSON = &mautrix.Filter{AccountData: none, Presence: none, Room: &mautrix.RoomFilter{Rooms: []id.RoomID{"!none:honeycomb.invalid"}}}
	syncer.OnSync(a.mach.ProcessSyncResponse)
	var once sync.Once
	syncer.OnSync(func(_ context.Context, resp *mautrix.RespSync, _ string) bool {
		// Synapse sends at most 100 at a time.
		if len(resp.ToDevice.Events) < 100 {
			once.Do(func() { close(a.caught) })
		}
		return true
	})
	a.cli.Syncer = syncer
	if setup != nil {
		setup()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.synced.Go(func() {
		for ctx.Err() == nil {
			err := a.cli.SyncWithContext(ctx)
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, mautrix.MUnknownToken) {
				log.Printf("AI access for %s: the session was signed out", a.sess.User)
				return
			}
			log.Printf("AI access for %s: sync stopped (%v), trying again", a.sess.User, err)
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
		}
	})
}

// catchUp waits a little for the message keys sent while nobody was
// connected. Synapse keeps them until then.
func (a *account) catchUp(ctx context.Context) {
	select {
	case <-a.caught:
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
}

// decrypt opens an encrypted event, fetching its key from the online backup
// when this device never got it.
func (a *account) decrypt(ctx context.Context, evt *event.Event) (*event.Event, error) {
	if a.mach == nil {
		return nil, a.shut
	}
	content, ok := evt.Content.Parsed.(*event.EncryptedEventContent)
	if !ok {
		return nil, errors.New("not an encrypted message")
	}
	out, err := a.mach.DecryptMegolmEvent(ctx, evt)
	if err == nil {
		return out, nil
	}
	if a.fetchFromBackup(ctx, evt.RoomID, content.SessionID) != nil {
		return nil, err
	}
	return a.mach.DecryptMegolmEvent(ctx, evt)
}

var errNoBackup = errors.New("not in the key backup")

func (a *account) fetchFromBackup(ctx context.Context, room id.RoomID, sess id.SessionID) error {
	if a.backup == nil {
		return errNoBackup
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if t, ok := a.missing[sess]; ok && time.Since(t) < 5*time.Minute {
		return errNoBackup
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Remember real misses, so a page of messages with one lost key doesn't
	// ask for it over and over. A failed request isn't one.
	missed := func(err error) error {
		if len(a.missing) > 5000 {
			clear(a.missing)
		}
		a.missing[sess] = time.Now()
		return err
	}
	for try := 0; ; try++ {
		if a.backupVersion == "" {
			v, err := a.cli.GetKeyBackupLatestVersion(ctx)
			if errors.Is(err, mautrix.MNotFound) {
				return missed(err)
			} else if err != nil {
				return err
			}
			a.backupVersion = v.Version
		}
		data, err := a.cli.GetKeyBackupForRoomAndSession(ctx, a.backupVersion, room, sess)
		if err != nil {
			// The backup may have been replaced since; look once more.
			if !errors.Is(err, mautrix.MNotFound) {
				return err
			}
			if try == 0 {
				a.backupVersion = ""
				continue
			}
			return missed(err)
		}
		key, err := data.SessionData.Decrypt(a.backup)
		if err != nil {
			return missed(err)
		}
		if _, err := a.mach.ImportRoomKeyFromBackup(ctx, a.backupVersion, room, sess, key); err != nil {
			return err
		}
		return nil
	}
}

var errEncryptedOff = errors.New("this chat is encrypted. To let your assistant use encrypted chats, open My account in Honeycomb and open them for its API key under AI access")

// The key was allowed to open encrypted chats, but what it opens is damaged
// or belongs to another device.
var errKeyStuck = errors.New("this API key no longer opens your encrypted chats. Open My account in Honeycomb and open them again under AI access")

// The app's sign-in didn't bring what opens them, while the key itself might.
var errSignInAgain = errors.New("an assistant signed in with this API key can't open your encrypted chats. Disconnect it and connect it again")

// send posts a text message as the account's owner, encrypted if the chat is.
func (a *account) send(ctx context.Context, room id.RoomID, content *event.MessageEventContent) (id.EventID, error) {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	// Ask the server every time: sending plain text to an encrypted chat is
	// the one mistake that can't be taken back.
	var enc event.EncryptionEventContent
	err := a.cli.StateEvent(ctx, room, event.StateEncryption, "", &enc)
	if errors.Is(err, mautrix.MNotFound) {
		resp, err := a.cli.SendMessageEvent(ctx, room, event.EventMessage, content)
		if err != nil {
			return "", err
		}
		return resp.EventID, nil
	} else if err != nil {
		return "", err
	}
	if a.mach == nil {
		return "", a.shut
	}
	a.rooms.set(room, &enc)
	members, err := a.cli.Members(ctx, room, mautrix.ReqMembers{NotMembership: event.MembershipLeave})
	if err != nil {
		return "", err
	}
	var users []id.UserID
	for _, m := range members.Chunk {
		if c := m.Content.AsMember(); m.StateKey != nil && (c.Membership == event.MembershipJoin || c.Membership == event.MembershipInvite) {
			users = append(users, id.UserID(*m.StateKey))
		}
	}
	// This session doesn't follow who joins, leaves or changes devices, so
	// every message gets a fresh key shared with exactly who's here now.
	if err := a.store.RemoveOutboundGroupSession(ctx, room); err != nil {
		return "", err
	}
	if _, err := a.mach.FetchKeys(ctx, users, true); err != nil {
		return "", fmt.Errorf("looking up the devices in the chat: %w", err)
	}
	if err := a.mach.ShareGroupSession(ctx, room, users); err != nil {
		return "", fmt.Errorf("sharing the message key: %w", err)
	}
	sealed, err := a.mach.EncryptMegolmEvent(ctx, room, event.EventMessage, content)
	if err != nil {
		return "", fmt.Errorf("encrypting: %w", err)
	}
	resp, err := a.cli.SendMessageEvent(ctx, room, event.EventEncrypted, sealed)
	if err != nil {
		return "", err
	}
	return resp.EventID, nil
}

// roomState tells the crypto code how rooms are encrypted. send fills it in.
type roomState struct {
	mu  sync.Mutex
	enc map[id.RoomID]*event.EncryptionEventContent
}

func (r *roomState) set(room id.RoomID, c *event.EncryptionEventContent) {
	r.mu.Lock()
	r.enc[room] = c
	r.mu.Unlock()
}

func (r *roomState) GetEncryptionEvent(_ context.Context, room id.RoomID) (*event.EncryptionEventContent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.enc[room], nil
}

func (r *roomState) IsEncrypted(ctx context.Context, room id.RoomID) (bool, error) {
	c, _ := r.GetEncryptionEvent(ctx, room)
	return c != nil, nil
}

func (r *roomState) GetHistoryVisibility(context.Context, id.RoomID) (*event.HistoryVisibilityEventContent, error) {
	return nil, nil
}

func (r *roomState) FindSharedRooms(context.Context, id.UserID) ([]id.RoomID, error) { return nil, nil }

// friendly turns the errors people can do something about into plain words.
func friendly(err error) error {
	switch {
	case errors.Is(err, mautrix.MUnknownToken):
		return errNotConnected
	case errors.Is(err, mautrix.MForbidden):
		return errors.New("you're not in that chat, or you're not allowed to do that there")
	case errors.Is(err, mautrix.MNotFound):
		return errors.New("no such chat or message")
	case errors.Is(err, mautrix.MLimitExceeded):
		return errors.New("Synapse is limiting how fast requests can be made; try again shortly")
	}
	// Other failures name internal addresses, which only the log needs.
	var network net.Error
	var matrix mautrix.HTTPError
	if errors.As(err, &network) || errors.As(err, &matrix) {
		log.Printf("AI access: %v", err)
		return errors.New("the Matrix server didn't answer properly; try again shortly")
	}
	return err
}
