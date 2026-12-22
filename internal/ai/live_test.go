package ai

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/crypto/backup"
	"maunium.net/go/mautrix/crypto/verificationhelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// These run against a real Synapse, started by tests/ai.sh.

type liveBackend struct{ url, asToken string }

func (b liveBackend) SynapseURL() string { return b.url }

func (b liveBackend) AISession(ctx context.Context, user, device string) (string, error) {
	cli, _ := mautrix.NewClient(b.url, "", b.asToken)
	resp, err := cli.Login(ctx, &mautrix.ReqLogin{Type: mautrix.AuthTypeAppservice, DeviceID: id.DeviceID(device),
		Identifier: mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: localpart(id.UserID(user))}})
	if err != nil {
		return "", err
	}
	return resp.AccessToken, nil
}

func (b liveBackend) EndAISession(ctx context.Context, token string) error {
	cli, _ := mautrix.NewClient(b.url, "", token)
	_, err := cli.Logout(ctx)
	if errors.Is(err, mautrix.MUnknownToken) {
		return nil
	}
	return err
}

// person is a test user's own app, with encryption set up like Nectar does.
type person struct {
	*account
	recovery string
	backup   *backup.MegolmBackupKey
	version  id.KeyBackupVersion

	// How the app answers a verification request: with emoji compared to
	// what want returns, nil to decline.
	verifier *verificationhelper.VerificationHelper
	want     func() []Emoji
}

// The app's side of approving AI access.
func (p *person) VerificationRequested(ctx context.Context, txn id.VerificationTransactionID, _ id.UserID, _ id.DeviceID) {
	go func() {
		if p.want == nil {
			p.verifier.CancelVerification(p.ctx(), txn, event.VerificationCancelCodeUser, "no thanks")
			return
		}
		p.verifier.AcceptVerification(p.ctx(), txn)
	}()
}
func (p *person) ctx() context.Context { return context.Background() }
func (p *person) VerificationReady(context.Context, id.VerificationTransactionID, id.DeviceID, bool, bool, *verificationhelper.QRCode) {
}
func (p *person) VerificationCancelled(context.Context, id.VerificationTransactionID, event.VerificationCancelCode, string) {
}
func (p *person) VerificationDone(context.Context, id.VerificationTransactionID, event.VerificationMethod) {
}
func (p *person) ShowSAS(_ context.Context, txn id.VerificationTransactionID, symbols []rune, _ []string, _ []int) {
	go func() {
		for range 100 {
			if want := p.want(); len(want) == len(symbols) {
				for i := range want {
					if want[i].Symbol != string(symbols[i]) {
						p.verifier.CancelVerification(p.ctx(), txn, event.VerificationCancelCodeSASMismatch, "different")
						return
					}
				}
				p.verifier.ConfirmSAS(p.ctx(), txn)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func newPerson(t *testing.T, url, name string) *person {
	t.Helper()
	ctx := t.Context()
	var nonce struct{ Nonce string }
	resp, err := http.Get(url + "/_synapse/admin/v1/register")
	if err != nil {
		t.Fatal(err)
	}
	json.NewDecoder(resp.Body).Decode(&nonce)
	resp.Body.Close()
	mac := hmac.New(sha1.New, []byte("test-shared-secret"))
	mac.Write([]byte(nonce.Nonce + "\x00" + name + "\x00pw\x00notadmin"))
	body, _ := json.Marshal(map[string]any{"nonce": nonce.Nonce, "username": name, "password": "pw", "displayname": strings.ToUpper(name[:1]) + name[1:], "mac": hex.EncodeToString(mac.Sum(nil))})
	resp, err = http.Post(url+"/_synapse/admin/v1/register", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		UserID string `json:"user_id"`
		Token  string `json:"access_token"`
		Device string `json:"device_id"`
	}
	json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	if reg.Token == "" {
		t.Fatalf("registering %s failed: HTTP %d", name, resp.StatusCode)
	}
	a := must[*account](t)(newAccount(session{User: reg.UserID, DeviceID: reg.Device, Token: reg.Token, chatKeys: chatKeys{PickleKey: "test"}}, url))
	if err := a.loadCrypto(ctx, filepath.Join(t.TempDir(), name+".db")); err != nil {
		t.Fatal(err)
	}
	if err := a.mach.ShareKeys(ctx, -1); err != nil {
		t.Fatal(err)
	}
	p := &person{account: a}
	p.recovery, _, err = a.mach.GenerateAndUploadCrossSigningKeysWithPassword(ctx, "pw", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.mach.SignOwnDevice(ctx, a.mach.OwnIdentity()); err != nil {
		t.Fatal(err)
	}
	a.cli.Crypto = toDeviceOnly{}
	p.verifier = verificationhelper.NewVerificationHelper(a.cli, a.mach, nil, p, false, false, true)
	a.cli.Crypto = nil // send encrypts by itself
	a.startSync(func() { err = p.verifier.Init(ctx) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	return p
}

// keepBackup stores every message key p has in an online backup whose key is
// in p's secret storage, as Nectar does.
func (p *person) keepBackup(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	p.backup = must[*backup.MegolmBackupKey](t)(backup.NewMegolmBackupKey())
	keyID, meta, err := p.mach.SSSS.GetDefaultKeyData(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key, err := meta.VerifyRecoveryKey(keyID, p.recovery)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.mach.SSSS.SetEncryptedAccountData(ctx, event.AccountDataMegolmBackupKey, p.backup.Bytes(), key); err != nil {
		t.Fatal(err)
	}
	// Other verified devices can ask for it.
	if err := p.store.PutSecret(ctx, id.SecretMegolmBackupV1, base64.RawStdEncoding.EncodeToString(p.backup.Bytes())); err != nil {
		t.Fatal(err)
	}
	auth := backup.MegolmAuthData{PublicKey: id.Ed25519(base64.RawStdEncoding.EncodeToString(p.backup.PublicKey().Bytes()))}
	v, err := p.cli.CreateKeyBackupVersion(ctx, &mautrix.ReqRoomKeysVersionCreate[backup.MegolmAuthData]{Algorithm: id.KeyBackupAlgorithmMegolmBackupV1, AuthData: auth})
	if err != nil {
		t.Fatal(err)
	}
	sessions := must[[]*crypto.InboundGroupSession](t)(p.store.GetAllGroupSessions(ctx).AsList())
	for _, s := range sessions {
		exported, err := s.Internal.Export(s.Internal.FirstKnownIndex())
		if err != nil {
			t.Fatal(err)
		}
		data := backup.MegolmSessionData{Algorithm: id.AlgorithmMegolmV1, SenderKey: s.SenderKey, SenderClaimedKeys: backup.SenderClaimedKeys{Ed25519: s.SigningKey}, SessionKey: string(exported)}
		sealed, err := backup.EncryptSessionData(p.backup, data)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(sealed)
		if _, err := p.cli.PutKeysInBackupForRoomAndSession(ctx, v.Version, s.RoomID, s.ID(), &mautrix.ReqKeyBackupData{SessionData: raw}); err != nil {
			t.Fatal(err)
		}
	}
}

func (p *person) say(t *testing.T, room id.RoomID, text string) id.EventID {
	t.Helper()
	ev, err := p.send(t.Context(), room, &event.MessageEventContent{MsgType: event.MsgText, Body: text})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// sees waits until p can read text in room.
func (p *person) sees(t *testing.T, room id.RoomID, text string) Message {
	t.Helper()
	var last []Message
	for range 40 {
		last, _, _ = p.history(t.Context(), room, "", 50)
		for _, m := range last {
			if m.Text == text {
				return m
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s never saw %q, only %+v", p.sess.User, text, last)
	return Message{}
}

func (p *person) room(t *testing.T, name string, encrypted bool, other *person) id.RoomID {
	t.Helper()
	req := &mautrix.ReqCreateRoom{Name: name, Preset: "trusted_private_chat", IsDirect: true, Invite: []id.UserID{other.cli.UserID}}
	if encrypted {
		empty := ""
		req.InitialState = []*event.Event{{Type: event.StateEncryption, StateKey: &empty, Content: event.Content{Parsed: &event.EncryptionEventContent{Algorithm: id.AlgorithmMegolmV1}}}}
	}
	resp, err := p.cli.CreateRoom(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.cli.JoinRoomByID(t.Context(), resp.RoomID); err != nil {
		t.Fatal(err)
	}
	return resp.RoomID
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = "matrix.ai.test"
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: url + "/ai/mcp", HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call runs a tool and returns its error text, or decodes its result.
func call(t *testing.T, cs *mcp.ClientSession, tool string, args, out any) string {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err.Error()
	}
	if res.IsError {
		return res.Content[0].(*mcp.TextContent).Text
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
	return ""
}

func TestLive(t *testing.T) {
	url := os.Getenv("HC_AI_SYNAPSE")
	if url == "" {
		t.Skip("run tests/ai.sh")
	}
	ctx := t.Context()
	alice, bob, eve := newPerson(t, url, "alice"), newPerson(t, url, "bob"), newPerson(t, url, "eve")

	st := must[*settings.Store](t)(settings.Open(t.TempDir()))
	must[settings.Settings](t)(st.Update(func(s *settings.Settings) error {
		s.ServerName, s.PublicBaseURL, s.SetupComplete = "ai.test", "https://matrix.ai.test/", true
		s.AI = settings.AI{Enabled: true, PublicURL: "https://matrix.ai.test/ai/"}
		return nil
	}))
	dir := t.TempDir()
	svc := must[*Service](t)(New(st, liveBackend{url, os.Getenv("HC_AI_AS_TOKEN")}, dir, testSign))
	t.Cleanup(func() {
		for _, p := range []*person{alice, eve} {
			svc.closeAccount(p.sess.User)
		}
	})
	srv := httptest.NewServer(svc)
	defer srv.Close()
	// open is the account a request with key gets.
	open := func(t *testing.T, key string) *person {
		a, release, err := svc.account(ctx, must[Key](t)(svc.store.lookup(key)))
		if err != nil {
			t.Fatal(err)
		}
		release()
		return &person{account: a}
	}
	plain := alice.room(t, "Plain chat", false, bob)
	secret := alice.room(t, "Secret chat", true, bob)
	private := bob.room(t, "Eve and Bob", true, eve)
	bob.say(t, plain, "hello in the open")
	bob.say(t, secret, "the old password is swordfish")
	bob.say(t, private, "alice must not see this")
	alice.sees(t, secret, "the old password is swordfish")
	alice.keepBackup(t)

	// A key that can send, and one that can only read.
	key := must[string](t)(svc.CreateKey(ctx, alice.sess.User, "Claude", true))
	readOnly := must[string](t)(svc.CreateKey(ctx, alice.sess.User, "Reader", false))
	eveKey := must[string](t)(svc.CreateKey(ctx, eve.sess.User, "Eve", true))
	cs := connect(t, srv.URL, key)

	var list listOut
	if e := call(t, cs, "list_chats", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	if len(list.Chats) != 2 {
		t.Fatalf("want alice's 2 chats, got %+v", list.Chats)
	}
	var msgs readOut
	if e := call(t, cs, "read_messages", map[string]any{"chat_id": plain}, &msgs); e != "" || len(msgs.Messages) != 1 || msgs.Messages[0].Text != "hello in the open" || msgs.Messages[0].Sender != "Bob" {
		t.Fatalf("plain chat: %q %+v", e, msgs)
	}
	var sent sendOut
	if e := call(t, cs, "send_message", map[string]any{"chat_id": plain, "text": "hi Bob", "reply_to": msgs.Messages[0].ID}, &sent); e != "" {
		t.Fatal(e)
	}
	if m := bob.sees(t, plain, "hi Bob"); m.ReplyTo != msgs.Messages[0].ID || m.Sender != "Alice" {
		t.Fatalf("bob got %+v", m)
	}

	t.Run("one person's key can't reach another's chats", func(t *testing.T) {
		for _, tool := range []string{"read_messages", "send_message", "search_messages"} {
			if e := call(t, cs, tool, map[string]any{"chat_id": private, "text": "x", "query": "alice"}, &struct{}{}); e == "" {
				t.Errorf("alice's key used %s on eve's chat", tool)
			}
		}
		var l listOut
		call(t, connect(t, srv.URL, eveKey), "list_chats", map[string]any{}, &l)
		if len(l.Chats) != 1 || l.Chats[0].ID != private.String() {
			t.Errorf("eve sees %+v", l.Chats)
		}
	})

	t.Run("a read-only key can't send", func(t *testing.T) {
		ro := connect(t, srv.URL, readOnly)
		tools := must[*mcp.ListToolsResult](t)(ro.ListTools(ctx, nil))
		for _, tool := range tools.Tools {
			if tool.Name == "send_message" || !tool.Annotations.ReadOnlyHint {
				t.Errorf("read-only key offers %s", tool.Name)
			}
		}
		if e := call(t, ro, "send_message", map[string]any{"chat_id": plain, "text": "x"}, &sent); e == "" {
			t.Error("read-only key sent a message")
		}
	})

	t.Run("encrypted chats stay closed without the recovery key", func(t *testing.T) {
		var m readOut
		if e := call(t, cs, "read_messages", map[string]any{"chat_id": secret}, &m); e != "" || len(m.Messages) != 1 || m.Messages[0].Kind != "unreadable" {
			t.Fatalf("%q %+v", e, m)
		}
		if e := call(t, cs, "send_message", map[string]any{"chat_id": secret, "text": "leak"}, &sent); !strings.Contains(e, "encrypted") {
			t.Fatalf("sending to an encrypted chat: %q", e)
		}
		if err := svc.EnableEncryption(ctx, alice.sess.User, eve.recovery); err == nil || !strings.Contains(err.Error(), "isn't your recovery key") {
			t.Fatalf("wrong recovery key: %v", err)
		}
		// The failed try must not leave an unverified device with keys.
		dev := id.DeviceID(must[session](t)(svc.readSession(alice.sess.User)).DeviceID)
		q := must[*mautrix.RespQueryKeys](t)(alice.cli.QueryKeys(ctx, &mautrix.ReqQueryKeys{DeviceKeys: mautrix.DeviceKeysRequest{alice.cli.UserID: {dev}}}))
		if _, ok := q.DeviceKeys[alice.cli.UserID][dev]; ok {
			t.Fatal("device keys were published")
		}
	})

	if err := svc.EnableEncryption(ctx, alice.sess.User, alice.recovery); err != nil {
		t.Fatal(err)
	}

	t.Run("encrypted chats work with it", func(t *testing.T) {
		if s := svc.Status(ctx, alice.sess.User); !s.Connected || !s.Encrypted || !s.History || len(s.Keys) != 2 {
			t.Fatalf("status %+v", s)
		}
		var m readOut
		if e := call(t, cs, "read_messages", map[string]any{"chat_id": secret}, &m); e != "" || m.Messages[0].Text != "the old password is swordfish" {
			t.Fatalf("old message from the backup: %q %+v", e, m)
		}
		bob.say(t, secret, "a new secret")
		aiSide := open(t, key)
		aiSide.sees(t, secret, "a new secret")
		if e := call(t, cs, "send_message", map[string]any{"chat_id": secret, "text": "sent by the assistant"}, &sent); e != "" {
			t.Fatal(e)
		}
		bob.sees(t, secret, "sent by the assistant")
		alice.sees(t, secret, "sent by the assistant") // and on her own app
		raw := must[*event.Event](t)(alice.cli.GetEvent(ctx, secret, id.EventID(sent.MessageID)))
		if raw.Type.Type != "m.room.encrypted" {
			t.Fatalf("sent as %s", raw.Type.Type)
		}
		var found searchOut
		if e := call(t, cs, "search_messages", map[string]any{"query": "Swordfish password"}, &found); e != "" || len(found.Results) != 1 || found.Results[0].ChatName != "Secret chat" {
			t.Fatalf("search: %q %+v", e, found)
		}
		// Bob's app must see the device as verified by alice.
		if _, err := bob.mach.FetchKeys(ctx, []id.UserID{alice.cli.UserID}, true); err != nil {
			t.Fatal(err)
		}
		dev, err := bob.store.GetDevice(ctx, alice.cli.UserID, id.DeviceID(aiSide.sess.DeviceID))
		if err != nil || dev == nil {
			t.Fatal("bob doesn't know the AI device", err)
		}
		if trust := must[id.TrustState](t)(bob.mach.ResolveTrustContext(ctx, dev)); trust < id.TrustStateCrossSignedTOFU {
			t.Fatalf("AI device trust is %s", trust)
		}
	})

	t.Run("edits, deletions and paging", func(t *testing.T) {
		first := bob.say(t, secret, "typo")
		edit := &event.MessageEventContent{MsgType: event.MsgText, Body: "* fixed", NewContent: &event.MessageEventContent{MsgType: event.MsgText, Body: "fixed"},
			RelatesTo: &event.RelatesTo{Type: event.RelReplace, EventID: first}}
		must[id.EventID](t)(bob.send(ctx, secret, edit))
		gone := bob.say(t, secret, "delete me")
		must[*mautrix.RespSendEvent](t)(bob.cli.RedactEvent(ctx, secret, gone))
		if m := open(t, key).sees(t, secret, "fixed"); !m.Edited || m.ID != first.String() {
			t.Fatalf("edit %+v", m)
		}
		var all []string
		cursor := ""
		for range 20 {
			var m readOut
			if e := call(t, cs, "read_messages", map[string]any{"chat_id": secret, "limit": 2, "before": cursor}, &m); e != "" {
				t.Fatal(e)
			}
			for i := len(m.Messages) - 1; i >= 0; i-- {
				all = append(all, m.Messages[i].Text)
			}
			if cursor = m.Older; cursor == "" {
				break
			}
		}
		want := "fixed|sent by the assistant|a new secret|the old password is swordfish"
		if got := strings.Join(all, "|"); got != want {
			t.Fatalf("paged back through %q, want %q", got, want)
		}
	})

	t.Run("what's on disk opens nothing without a key", func(t *testing.T) {
		svc.closeAccount(alice.sess.User)
		sess := must[session](t)(svc.readSession(alice.sess.User))
		if sess.PickleKey != "" || len(sess.BackupKey) > 0 || len(sess.Locked) != 2 {
			t.Fatalf("stored session: %d locks, keys readable: %v", len(sess.Locked), sess.PickleKey != "")
		}
		k := svc.store.keysOf(alice.sess.User)[0] // as stored, without a request
		a, _, err := svc.account(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		if a.mach != nil {
			t.Fatal("the message keys opened without the API key")
		}
		if _, err := unlock(seedOf(eveKey), sess.Locked[k.ID], sess.User, sess.DeviceID); err == nil {
			t.Fatal("eve's key opened alice's lock")
		}
	})

	t.Run("messages sent while it was locked can be read", func(t *testing.T) {
		svc.closeAccount(alice.sess.User)
		bob.say(t, secret, "while you were out")
		var m readOut
		if e := call(t, cs, "read_messages", map[string]any{"chat_id": secret, "limit": 1}, &m); e != "" || m.Messages[0].Text != "while you were out" {
			t.Fatalf("%q %+v", e, m)
		}
		if e := call(t, cs, "send_message", map[string]any{"chat_id": secret, "text": "after a restart"}, &sent); e != "" {
			t.Fatal(e)
		}
		bob.sees(t, secret, "after a restart")
	})

	readsSecret := func(t *testing.T, token string) bool {
		t.Helper()
		var m readOut
		if e := call(t, connect(t, srv.URL, token), "read_messages", map[string]any{"chat_id": secret, "limit": 1}, &m); e != "" {
			t.Fatal(e)
		}
		return m.Messages[0].Kind != "unreadable"
	}

	t.Run("apps signed in with OAuth open encrypted chats too", func(t *testing.T) {
		k := must[Key](t)(svc.store.lookup(key))
		pair := must[tokens](t)(svc.store.addGrant(k.ID, "app", "client", k.seed))
		svc.closeAccount(alice.sess.User)
		if !readsSecret(t, pair.access) {
			t.Error("not with the first token")
		}
		next := must[tokens](t)(svc.store.refresh(pair.refresh, "client"))
		twin := must[tokens](t)(svc.store.refresh(pair.refresh, "client"))
		for _, p := range []tokens{next, twin} {
			svc.closeAccount(alice.sess.User)
			if !readsSecret(t, p.access) {
				t.Error("not after refreshing")
			}
		}
	})

	t.Run("a newer key waits for another device to approve it", func(t *testing.T) {
		newer := must[string](t)(svc.CreateKey(ctx, alice.sess.User, "Newer", false))
		// Even while an older key has the chats open.
		if !readsSecret(t, key) || readsSecret(t, newer) {
			t.Fatal("a new key opened encrypted chats by itself")
		}
		ends := func(want string) Approval {
			t.Helper()
			for range 400 {
				if a := svc.approvalOf(alice.sess.User); a != nil && (a.State == want || a.State == "failed") {
					return *a
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Fatalf("still %+v, want %s", svc.approvalOf(alice.sess.User), want)
			return Approval{}
		}
		start := func() {
			t.Helper()
			if err := svc.StartApproval(ctx, alice.sess.User); err != nil {
				t.Fatal(err)
			}
		}
		devices := func() int {
			q := must[*mautrix.RespQueryKeys](t)(alice.cli.QueryKeys(ctx, &mautrix.ReqQueryKeys{DeviceKeys: mautrix.DeviceKeysRequest{alice.cli.UserID: {}}}))
			return len(q.DeviceKeys[alice.cli.UserID])
		}
		before := devices()

		alice.want = nil
		start()
		if a := ends("failed"); !strings.Contains(a.Problem, "declined") {
			t.Fatalf("%+v", a)
		}
		var shown []Emoji
		alice.want = func() []Emoji { return shown }
		start()
		if a := ends("compare"); len(a.Emoji) != 7 {
			t.Fatalf("%+v", a)
		}
		if err := svc.ConfirmApproval(ctx, alice.sess.User, false); err != nil {
			t.Fatal(err)
		}
		if a := ends("failed"); !strings.Contains(a.Problem, "didn't match") {
			t.Fatalf("%+v", a)
		}
		if n := devices(); n != before {
			t.Fatalf("%d devices after failed tries, %d before", n, before)
		}
		if !readsSecret(t, key) || readsSecret(t, newer) {
			t.Fatal("a failed try changed what the keys open")
		}

		// The approved device is new, so older messages come from the
		// backup, which real apps keep up to date.
		alice.keepBackup(t)
		var mu sync.Mutex
		shown = nil
		alice.want = func() []Emoji { mu.Lock(); defer mu.Unlock(); return shown }
		start()
		a := ends("compare")
		mu.Lock()
		shown = a.Emoji
		mu.Unlock()
		if err := svc.ConfirmApproval(ctx, alice.sess.User, true); err != nil {
			t.Fatal(err)
		}
		if a := ends("done"); a.State != "done" {
			t.Fatalf("%+v", a)
		}
		if s := svc.Status(ctx, alice.sess.User); !s.Connected || !s.Encrypted || !s.History || s.Outdated {
			t.Fatalf("status %+v", s)
		}
		for _, k := range []string{key, readOnly, newer} {
			if !readsSecret(t, k) {
				t.Error("a key still can't read")
			}
		}
		if n := devices(); n != before {
			t.Fatalf("%d devices, want the new one instead of the old one: %d", n, before)
		}
		if left, _ := filepath.Glob(svc.signOutPath("*")); len(left) > 0 {
			t.Errorf("still to sign out: %s", left)
		}
		if svc.pending[alice.sess.User].a != nil {
			t.Error("the finished approval still holds the chat keys")
		}

		// More devices write than there are one-time keys, while locked.
		svc.closeAccount(alice.sess.User)
		dev := id.DeviceID(must[session](t)(svc.readSession(alice.sess.User)).DeviceID)
		for range 60 {
			must[*mautrix.RespClaimKeys](t)(eve.cli.ClaimKeys(ctx, &mautrix.ReqClaimKeys{OneTimeKeys: mautrix.OneTimeKeysRequest{alice.cli.UserID: {dev: id.KeyAlgorithmSignedCurve25519}}}))
		}
		bob.say(t, secret, "after the one-time keys ran out")
		if !readsSecret(t, key) {
			t.Error("no key reached the device once its one-time keys ran out")
		}
	})

	t.Run("the latest message skips edits", func(t *testing.T) {
		if e := call(t, cs, "list_chats", map[string]any{"query": "secret chat"}, &list); e != "" || len(list.Chats) != 1 || list.Chats[0].Last == nil {
			t.Fatalf("%q %+v", e, list)
		}
		first := bob.say(t, plain, "see you at 6")
		must[id.EventID](t)(bob.send(ctx, plain, &event.MessageEventContent{MsgType: event.MsgText, Body: "* see you at 7", NewContent: &event.MessageEventContent{MsgType: event.MsgText, Body: "see you at 7"},
			RelatesTo: &event.RelatesTo{Type: event.RelReplace, EventID: first}}))
		if e := call(t, cs, "list_chats", map[string]any{"query": "plain chat"}, &list); e != "" || list.Chats[0].Last == nil || list.Chats[0].Last.Text != "see you at 7" {
			t.Fatalf("%q %+v", e, list.Chats[0].Last)
		}
	})

	t.Run("after an encryption reset the new recovery key fixes it", func(t *testing.T) {
		if s := svc.Status(ctx, alice.sess.User); s.Outdated {
			t.Fatalf("outdated before the reset: %+v", s)
		}
		old := alice.recovery
		var err error
		if alice.recovery, _, err = alice.mach.GenerateAndUploadCrossSigningKeysWithPassword(ctx, "pw", ""); err != nil {
			t.Fatal(err)
		}
		alice.keepBackup(t)
		if s := svc.Status(ctx, alice.sess.User); !s.Outdated || !s.Encrypted {
			t.Fatalf("the reset went unnoticed: %+v", s)
		}
		if err := svc.EnableEncryption(ctx, alice.sess.User, old); err == nil {
			t.Fatal("the old recovery key was accepted")
		}
		var m readOut
		if e := call(t, cs, "read_messages", map[string]any{"chat_id": secret, "limit": 1}, &m); e != "" || m.Messages[0].Kind == "unreadable" {
			t.Fatalf("a failed try broke reading: %q %+v", e, m)
		}
		if err := svc.EnableEncryption(ctx, alice.sess.User, alice.recovery); err != nil {
			t.Fatal(err)
		}
		if s := svc.Status(ctx, alice.sess.User); s.Outdated || !s.History {
			t.Fatalf("still outdated: %+v", s)
		}
	})

	t.Run("signing the device out stops it, and reconnecting starts afresh", func(t *testing.T) {
		sess := must[session](t)(svc.readSession(alice.sess.User))
		ai, _ := mautrix.NewClient(url, alice.cli.UserID, sess.Token)
		must[*mautrix.RespLogout](t)(ai.Logout(ctx))
		if s := svc.Status(ctx, alice.sess.User); s.Connected || s.Problem == "" {
			t.Fatalf("status %+v", s)
		}
		if err := svc.Reconnect(ctx, alice.sess.User); err != nil {
			t.Fatal(err)
		}
		if s := svc.Status(ctx, alice.sess.User); !s.Connected || s.Encrypted {
			t.Fatalf("status %+v", s)
		}
	})

	t.Run("deleting the keys ends everything", func(t *testing.T) {
		sess := must[session](t)(svc.readSession(alice.sess.User))
		for _, k := range svc.Status(ctx, alice.sess.User).Keys {
			if err := svc.DeleteKey(ctx, eve.sess.User, k.ID); err == nil {
				t.Fatal("eve deleted alice's key")
			}
			if err := svc.DeleteKey(ctx, alice.sess.User, k.ID); err != nil {
				t.Fatal(err)
			}
		}
		if e := call(t, cs, "list_chats", map[string]any{}, &list); e == "" {
			t.Fatal("a deleted key still works")
		}
		ai, _ := mautrix.NewClient(url, alice.cli.UserID, sess.Token)
		if _, err := ai.Whoami(ctx); !errors.Is(err, mautrix.MUnknownToken) {
			t.Fatalf("the Matrix session is still alive: %v", err)
		}
		if _, err := os.Stat(svc.userDir(alice.sess.User)); !os.IsNotExist(err) {
			t.Fatal("alice's session files are still there")
		}
	})
}
