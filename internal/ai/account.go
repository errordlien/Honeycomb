package ai

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/url"
	"sync"
	"time"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/crypto/backup"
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

	cancel context.CancelFunc
	synced sync.WaitGroup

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
	return &account{sess: sess, cli: cli, missing: map[id.SessionID]time.Time{}}, nil
}

func (a *account) close() {
	if a.cancel != nil {
		a.cancel()
		a.synced.Wait()
	}
	if a.db != nil {
		a.db.Close()
	}
}

// check makes sure the session still works and is still this person's.
func (a *account) check(ctx context.Context) error {
	who, err := a.cli.Whoami(ctx)
	if err != nil {
		return err
	}
	if who.UserID != a.cli.UserID {
		return errors.New("the session belongs to another account")
	}
	return nil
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
	return nil
}

// verify sets the device up for encryption with the person's recovery key.
// Everything the key unlocks is checked before this device's keys are
// published; published reports whether that happened.
func (a *account) verify(ctx context.Context, db, recoveryKey string) (backupKey []byte, published bool, err error) {
	if err := a.loadCrypto(ctx, db); err != nil {
		return nil, false, err
	}
	keyID, meta, err := a.mach.SSSS.GetDefaultKeyData(ctx)
	if errors.Is(err, ssss.ErrNoDefaultKeyID) || errors.Is(err, mautrix.MNotFound) {
		return nil, false, errors.New("your account has no recovery key yet. Set one up in Nectar under Settings, Encryption, then come back")
	} else if err != nil {
		return nil, false, err
	}
	key, err := meta.VerifyRecoveryKey(keyID, recoveryKey)
	if err != nil && !errors.Is(err, ssss.ErrUnverifiableKey) {
		return nil, false, errors.New("that isn't your recovery key. It's the long code you saved when you set up encryption, not your password")
	}
	if err := a.mach.FetchCrossSigningKeysFromSSSS(ctx, key); err != nil {
		return nil, false, fmt.Errorf("the recovery key didn't open your account's signing keys: %w", err)
	}
	// The private signing keys are only needed for the one signature below.
	defer func() { a.mach.CrossSigningKeys = nil }()
	current, err := a.mach.GetCrossSigningPublicKeys(ctx, a.cli.UserID)
	if err != nil {
		return nil, false, err
	}
	if ours := a.mach.CrossSigningKeys.PublicKeys(); current == nil || current.MasterKey != ours.MasterKey || current.SelfSigningKey != ours.SelfSigningKey {
		return nil, false, errors.New("the recovery key is for an older encryption identity. Use the one from your latest reset")
	}
	backupKey, err = a.fetchBackupKey(ctx, key)
	if err != nil {
		return nil, false, err
	}
	if err := a.mach.ShareKeys(ctx, -1); err != nil {
		return nil, true, fmt.Errorf("publishing the device's keys: %w", err)
	}
	if err := a.mach.SignOwnDevice(ctx, a.mach.OwnIdentity()); err != nil {
		return nil, true, fmt.Errorf("verifying the device: %w", err)
	}
	return backupKey, true, nil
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
// asks for no rooms at all, so it costs Synapse next to nothing.
func (a *account) startSync() {
	syncer := mautrix.NewDefaultSyncer()
	none := &mautrix.FilterPart{NotTypes: []event.Type{{Type: "*"}}}
	// Synapse refuses wildcards for rooms, and an empty list means all of
	// them, so ask for one that doesn't exist.
	syncer.FilterJSON = &mautrix.Filter{AccountData: none, Presence: none, Room: &mautrix.RoomFilter{Rooms: []id.RoomID{"!none:honeycomb.invalid"}}}
	syncer.OnSync(a.mach.ProcessSyncResponse)
	a.cli.Syncer = syncer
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

// decrypt opens an encrypted event, fetching its key from the online backup
// when this device never got it.
func (a *account) decrypt(ctx context.Context, evt *event.Event) (*event.Event, error) {
	if a.mach == nil {
		return nil, errEncryptedOff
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
	// Remember the miss, so a page of messages with one lost key doesn't
	// ask for it over and over. Success clears it.
	if len(a.missing) > 5000 {
		clear(a.missing)
	}
	a.missing[sess] = time.Now()
	for try := 0; ; try++ {
		if a.backupVersion == "" {
			v, err := a.cli.GetKeyBackupLatestVersion(ctx)
			if err != nil {
				return err
			}
			a.backupVersion = v.Version
		}
		data, err := a.cli.GetKeyBackupForRoomAndSession(ctx, a.backupVersion, room, sess)
		if err != nil {
			// The backup may have been replaced since; look once more.
			a.backupVersion = ""
			if try == 0 && errors.Is(err, mautrix.MNotFound) {
				continue
			}
			return err
		}
		key, err := data.SessionData.Decrypt(a.backup)
		if err != nil {
			return err
		}
		if _, err := a.mach.ImportRoomKeyFromBackup(ctx, a.backupVersion, room, sess, key); err != nil {
			return err
		}
		delete(a.missing, sess)
		return nil
	}
}

var errEncryptedOff = errors.New("this chat is encrypted. To let your assistant use encrypted chats, open My account in Honeycomb and add your recovery key under AI access")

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
		return "", errEncryptedOff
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
	return err
}
