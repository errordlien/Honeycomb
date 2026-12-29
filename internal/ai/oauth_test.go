package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

func testSign(msg string) string { return hash("test secret " + msg) }

type fakeBackend struct {
	ended int
	err   error
}

func (*fakeBackend) AISession(context.Context, string, string) (string, error) { return "syt_x", nil }
func (f *fakeBackend) EndAISession(context.Context, string) error {
	if f.err == nil {
		f.ended++
	}
	return f.err
}
func (*fakeBackend) SynapseURL() string { return "http://127.0.0.1:1" }

func testService(t *testing.T) *Service {
	t.Helper()
	st, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.Update(func(s *settings.Settings) error {
		s.ServerName, s.SetupComplete = "example.com", true
		s.AI = settings.AI{Enabled: true, PublicURL: "https://ai.example.com/"}
		return nil
	})
	svc, err := New(st, &fakeBackend{}, t.TempDir(), testSign)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func do(svc *Service, method, target, contentType, body string) *http.Response {
	r := httptest.NewRequest(method, "https://ai.example.com"+target, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, r)
	return w.Result()
}

func decode(t *testing.T, r *http.Response) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

const form = "application/x-www-form-urlencoded"

// signIn walks an app through registration and the sign-in page.
func signIn(t *testing.T, svc *Service, key, redirect string) (clientID, verifier string, answer *http.Response) {
	t.Helper()
	reg := decode(t, do(svc, "POST", "/oauth/register", "application/json", `{"client_name":"ChatGPT","redirect_uris":["`+redirect+`"],"token_endpoint_auth_method":"none"}`))
	clientID, _ = reg["client_id"].(string)
	verifier = strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {clientID}, "redirect_uri": {redirect}, "response_type": {"code"}, "state": {"st&1"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {"https://ai.example.com/mcp"}}
	page := do(svc, "GET", "/oauth/authorize?"+q.Encode(), "", "")
	html, _ := io.ReadAll(page.Body)
	if page.StatusCode != 200 || !strings.Contains(string(html), "Connect ChatGPT to your chats?") {
		t.Fatalf("sign-in page: HTTP %d %s", page.StatusCode, html)
	}
	q.Set("api_key", key)
	return clientID, verifier, do(svc, "POST", "/oauth/authorize", form, q.Encode())
}

func TestOAuthSignIn(t *testing.T) {
	svc := testService(t)
	const user, redirect = "@a:example.com", "https://chatgpt.com/connector_platform_oauth_redirect"
	key, err := svc.CreateKey(t.Context(), user, "ChatGPT", true)
	if err != nil {
		t.Fatal(err)
	}

	// Without a key the app is pointed at the sign-in.
	r := do(svc, "POST", "/mcp", "application/json", "{}")
	if r.StatusCode != 401 || !strings.Contains(r.Header.Get("WWW-Authenticate"), `resource_metadata="https://ai.example.com/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("HTTP %d %q", r.StatusCode, r.Header.Get("WWW-Authenticate"))
	}
	if m := decode(t, do(svc, "GET", "/.well-known/oauth-protected-resource/mcp", "", "")); m["resource"] != "https://ai.example.com/mcp" {
		t.Fatalf("metadata %v", m)
	}

	if _, _, bad := signIn(t, svc, "hny_wrong", redirect); bad.StatusCode != 401 {
		t.Fatalf("a wrong key got HTTP %d", bad.StatusCode)
	}
	clientID, verifier, answer := signIn(t, svc, key, redirect)
	loc, _ := url.Parse(answer.Header.Get("Location"))
	if answer.StatusCode != 303 || loc.Host != "chatgpt.com" || loc.Query().Get("state") != "st&1" || loc.Query().Get("iss") != "https://ai.example.com" {
		t.Fatalf("HTTP %d to %s", answer.StatusCode, loc)
	}
	if strings.Contains(loc.String(), key) {
		t.Fatal("the key was sent to the app")
	}
	swap := url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {loc.Query().Get("code")}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
	tok := decode(t, do(svc, "POST", "/oauth/token", form, swap.Encode()))
	access, _ := tok["access_token"].(string)
	if k, err := svc.store.lookup(access); err != nil || k.User != user {
		t.Fatalf("access token: %v %v", k, err)
	}
	if again := do(svc, "POST", "/oauth/token", form, swap.Encode()); again.StatusCode != 400 {
		t.Fatal("a code worked twice")
	}
	if apps := svc.store.apps(svc.store.keysOf(user)[0].ID); len(apps) != 1 || apps[0] != "ChatGPT" {
		t.Fatalf("apps %v", apps)
	}

	// Refreshing gives a new pair and ends the old access token.
	ref := url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {tok["refresh_token"].(string)}}
	next := decode(t, do(svc, "POST", "/oauth/token", form, ref.Encode()))
	if _, err := svc.store.lookup(next["access_token"].(string)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.lookup(access); err == nil {
		t.Fatal("the old access token still works")
	}
	// Two workers refreshing at once both keep a working pair.
	twin := decode(t, do(svc, "POST", "/oauth/token", form, ref.Encode()))
	for _, pair := range []map[string]any{next, twin} {
		if _, err := svc.store.lookup(pair["access_token"].(string)); err != nil {
			t.Fatal("a parallel refresh ended the other one's token")
		}
	}
	svc.store.update(func(s *stateFile) error { s.Grants[0].PrevUntil = time.Now().Add(-time.Second); return nil })
	if r := do(svc, "POST", "/oauth/token", form, ref.Encode()); r.StatusCode != 400 || decode(t, r)["error"] != "invalid_grant" {
		t.Fatal("an old refresh token still works")
	}
	// Someone else may hold it, so the app is signed out.
	if _, err := svc.store.lookup(next["access_token"].(string)); err == nil {
		t.Fatal("a replayed refresh token left the app signed in")
	}
	clientID, verifier, answer = signIn(t, svc, key, redirect)
	loc, _ = url.Parse(answer.Header.Get("Location"))
	swap.Set("client_id", clientID)
	swap.Set("code_verifier", verifier)
	swap.Set("code", loc.Query().Get("code"))
	next = decode(t, do(svc, "POST", "/oauth/token", form, swap.Encode()))

	// A refresh token isn't a way in by itself, and an access token can't
	// be used to connect more apps.
	if _, err := svc.store.lookup(next["refresh_token"].(string)); err == nil {
		t.Fatal("a refresh token opened the chats")
	}
	if _, _, r := signIn(t, svc, next["access_token"].(string), redirect); r.StatusCode != 401 {
		t.Fatal("an access token connected another app")
	}

	// Deleting the key disconnects the app and signs the session out.
	if err := svc.DeleteKey(t.Context(), user, svc.store.keysOf(user)[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.lookup(next["access_token"].(string)); !errors.Is(err, errBadToken) {
		t.Fatal("the app outlived its key")
	}
	if n := svc.backend.(*fakeBackend).ended; n != 1 {
		t.Fatalf("sessions ended: %d", n)
	}
}

func TestOAuthRefusals(t *testing.T) {
	svc := testService(t)
	key, _ := svc.CreateKey(t.Context(), "@a:example.com", "k", true)
	for _, u := range []string{"http://evil.example/cb", "javascript:alert(1)", "https://user@evil.example/", "/cb", "ftp://localhost/", "https://a;script-src.example/"} {
		if r := do(svc, "POST", "/oauth/register", "application/json", `{"redirect_uris":["`+u+`"]}`); r.StatusCode != 400 {
			t.Errorf("registered %s", u)
		}
	}
	clientID, _, answer := signIn(t, svc, key, "http://localhost:3000/callback")
	loc, _ := url.Parse(answer.Header.Get("Location"))
	get := func(change url.Values) *http.Response {
		q := url.Values{"client_id": {clientID}, "redirect_uri": {"http://localhost:3000/callback"}, "response_type": {"code"}, "code_challenge": {strings.Repeat("c", 43)}, "code_challenge_method": {"S256"}}
		for k := range change {
			q.Set(k, change.Get(k))
		}
		return do(svc, "GET", "/oauth/authorize?"+q.Encode(), "", "")
	}
	if r := get(url.Values{"redirect_uri": {"http://localhost:4999/callback"}}); r.StatusCode != 200 {
		t.Errorf("another local port: HTTP %d", r.StatusCode)
	}
	for _, bad := range []url.Values{{"redirect_uri": {"https://evil.example/"}}, {"redirect_uri": {"http://localhost:3000/other"}}, {"client_id": {clientID + "x"}}, {"client_id": {"nope"}}} {
		if r := get(bad); r.StatusCode != 400 || r.Header.Get("Location") != "" {
			t.Errorf("%v: HTTP %d to %q", bad, r.StatusCode, r.Header.Get("Location"))
		}
	}
	if r := get(url.Values{"code_challenge_method": {"plain"}}); r.StatusCode != 400 || r.Header.Get("Location") != "" {
		t.Error("PKCE plain accepted")
	}
	if r := get(url.Values{"resource": {"https://other.example/mcp"}}); r.StatusCode != 400 || r.Header.Get("Location") != "" {
		t.Error("another resource accepted")
	}
	// The wrong verifier burns the code.
	swap := url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {loc.Query().Get("code")}, "code_verifier": {"wrong"}}
	for range 2 {
		if r := do(svc, "POST", "/oauth/token", form, swap.Encode()); r.StatusCode != 400 {
			t.Error("wrong verifier accepted")
		}
		swap.Set("code_verifier", strings.Repeat("v", 50))
	}
}

func TestAIHostIsolation(t *testing.T) {
	svc := testService(t)
	for host, want := range map[string]bool{"ai.example.com": true, "AI.example.com:443": true, "ai.example.com.": true, "example.com": false, "192.168.1.10:8080": false, "": false} {
		if got := svc.Handles(&http.Request{Host: host, URL: &url.URL{Path: "/x"}}); got != want {
			t.Errorf("Handles(%q) = %v", host, got)
		}
	}
	for _, p := range []string{"/", "/api/state", "/api/login", "/assets/x.js"} {
		if r := do(svc, "GET", p, "", ""); r.StatusCode != 404 {
			t.Errorf("%s answered HTTP %d on the AI address", p, r.StatusCode)
		}
	}
	svc.settings.Update(func(s *settings.Settings) error { s.AI.Enabled = false; return nil })
	if r := do(svc, "GET", "/.well-known/oauth-authorization-server", "", ""); r.StatusCode != 404 || !svc.Handles(&http.Request{Host: "ai.example.com", URL: &url.URL{Path: "/"}}) {
		t.Error("the AI address must stay closed when AI access is off")
	}
	if _, err := svc.CreateKey(t.Context(), "@a:example.com", "k", true); err == nil {
		t.Error("made a key while AI access is off")
	}
}

func TestAIAddressReused(t *testing.T) {
	svc := testService(t)
	svc.settings.Update(func(s *settings.Settings) error {
		s.AI.Enabled, s.Auth.HoneycombURL = false, "https://ai.example.com/"
		return nil
	})
	if svc.Handles(&http.Request{Host: "ai.example.com", URL: &url.URL{Path: "/"}}) {
		t.Error("the old AI address still hides what took it over")
	}
}

func TestForget(t *testing.T) {
	svc := testService(t)
	gone, _ := svc.CreateKey(t.Context(), "@a:example.com", strings.Repeat("键", 60), true)
	stays, err := svc.CreateKey(t.Context(), "@b:example.com", "k", true)
	if err != nil || gone == "" {
		t.Fatal("couldn't make keys", err)
	}
	if err := svc.Forget(t.Context(), "@a:example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.lookup(gone); err == nil {
		t.Error("the key outlived the account")
	}
	if _, err := svc.readSession("@a:example.com"); err == nil {
		t.Error("the session outlived the account")
	}
	if _, err := svc.store.lookup(stays); err != nil {
		t.Error("someone else's key went too")
	}
}

// While Synapse is out of reach nothing may be deleted.
func TestReconnectKeepsWorkingSession(t *testing.T) {
	svc := testService(t)
	svc.CreateKey(t.Context(), "@a:example.com", "k", true)
	before, _ := svc.readSession("@a:example.com")
	if err := svc.Reconnect(t.Context(), "@a:example.com"); err == nil {
		t.Error("reconnected without a server")
	}
	if after, err := svc.readSession("@a:example.com"); err != nil || after.DeviceID != before.DeviceID {
		t.Error("the session was thrown away", err)
	}
	if st := svc.Status(t.Context(), "@a:example.com"); st.Ended || st.Problem == "" {
		t.Errorf("status %+v", st)
	}
}

func TestSendLimit(t *testing.T) {
	svc := testService(t)
	n := 0
	for range 50 {
		if svc.allow("a") {
			n++
		}
	}
	if n != 20 || !svc.allow("b") {
		t.Fatalf("allowed %d", n)
	}
}

// On the Matrix address only AI access's own paths are taken.
func TestSharedAddress(t *testing.T) {
	svc := testService(t)
	svc.settings.Update(func(s *settings.Settings) error {
		s.PublicBaseURL, s.AI.PublicURL = "https://matrix.example.com/", "https://matrix.example.com/api/ai/"
		return nil
	})
	pattern := regexp.MustCompile(PathPattern(svc.settings.Get().AI))
	for path, want := range map[string]int{
		"/api/ai/mcp": 401, "/api/ai/oauth/authorize": 400,
		"/.well-known/oauth-protected-resource/api/ai/mcp": 200, "/.well-known/oauth-authorization-server/api/ai": 200,
		"/api/ai/.well-known/oauth-authorization-server": 200,
		"/mcp": 0, "/api/state": 0, "/api/ai2/mcp": 0, "/api/ai": 0, "/": 0, "/_matrix/client/versions": 0,
		"/.well-known/oauth-authorization-server": 0, "/.well-known/oauth-authorization-server/api/ai2": 0, "/.well-known/matrix/client": 0,
	} {
		handled := svc.Handles(&http.Request{Host: "matrix.example.com", URL: &url.URL{Path: path}})
		if handled != (want != 0) || pattern.MatchString(path) != handled {
			t.Errorf("%s: handled %v, proxied %v", path, handled, pattern.MatchString(path))
		}
		if want != 0 {
			if r := do(svc, "GET", path, "", ""); r.StatusCode != want {
				t.Errorf("%s: HTTP %d, want %d", path, r.StatusCode, want)
			}
		}
	}
	const base = "https://matrix.example.com/api/ai"
	if m := decode(t, do(svc, "GET", "/.well-known/oauth-authorization-server/api/ai", "", "")); m["issuer"] != base || m["token_endpoint"] != base+"/oauth/token" {
		t.Errorf("metadata %v", m)
	}
	m := decode(t, do(svc, "GET", "/.well-known/oauth-protected-resource/api/ai/mcp", "", ""))
	if m["resource"] != base+"/mcp" {
		t.Errorf("metadata %v", m)
	}
	if h := do(svc, "POST", "/api/ai/mcp", "application/json", "{}").Header.Get("WWW-Authenticate"); !strings.Contains(h, "https://matrix.example.com/.well-known/oauth-protected-resource/api/ai/mcp") {
		t.Errorf("WWW-Authenticate %q", h)
	}
	reg := decode(t, do(svc, "POST", "/api/ai/oauth/register", "application/json", `{"redirect_uris":["https://app.example/cb"]}`))
	q := url.Values{"client_id": {reg["client_id"].(string)}, "response_type": {"code"}, "code_challenge": {strings.Repeat("c", 43)}, "code_challenge_method": {"S256"}, "resource": {base + "/mcp"}}
	page, _ := io.ReadAll(do(svc, "GET", "/api/ai/oauth/authorize?"+q.Encode(), "", "").Body)
	if !strings.Contains(string(page), `action="/api/ai/oauth/authorize"`) {
		t.Errorf("sign-in form: %s", page)
	}
}

// The tokens an app gets carry the API key's seed, and nothing stored does.
func TestLocks(t *testing.T) {
	svc := testService(t)
	const user = "@a:example.com"
	secret, err := svc.CreateKey(t.Context(), user, "k", true)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := svc.store.lookup(secret)
	want := chatKeys{PickleKey: "pickle", BackupKey: []byte("backup")}
	locked, err := want.lock(k.Public, user, "DEV")
	if err != nil {
		t.Fatal(err)
	}
	opens := func(token string) bool {
		k, err := svc.store.lookup(token)
		if err != nil {
			t.Fatal(err)
		}
		got, err := unlock(k.seed, locked, user, "DEV")
		return err == nil && got.PickleKey == "pickle" && string(got.BackupKey) == "backup"
	}
	pair, err := svc.store.addGrant(k.ID, "app", "client", k.seed)
	if err != nil {
		t.Fatal(err)
	}
	next, err := svc.store.refresh(pair.refresh, "client")
	if err != nil {
		t.Fatal(err)
	}
	twin, err := svc.store.refresh(pair.refresh, "client")
	if err != nil {
		t.Fatal(err)
	}
	last, err := svc.store.refresh(next.refresh, "client")
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"key": secret, "parallel refresh": twin.access, "second refresh": last.access} {
		if !opens(token) {
			t.Errorf("%s doesn't open the lock", name)
		}
	}
	if _, err := unlock(k.seed, locked, user, "OTHER"); err == nil {
		t.Error("the lock opened for another device")
	}
	if _, err := unlock(nil, locked, user, "DEV"); err == nil {
		t.Error("the lock opened without a seed")
	}
	stored, _ := os.ReadFile(svc.store.path)
	for _, seed := range [][]byte{k.seed, []byte(secret), []byte(last.access)} {
		if bytes.Contains(stored, seed) || bytes.Contains(stored, []byte(base64.StdEncoding.EncodeToString(seed))) {
			t.Error("a secret is stored")
		}
	}
}

// A key that should open the chats but doesn't says so, on My account and to
// the assistant, and approving again is offered.
func TestStuckKey(t *testing.T) {
	svc := testService(t)
	const user = "@a:example.com"
	secret, err := svc.CreateKey(t.Context(), user, "k", true)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := svc.store.lookup(secret)
	sess, err := svc.readSession(user)
	if err != nil {
		t.Fatal(err)
	}
	// Locked for another device, as after a mixed-up restore.
	locked, err := chatKeys{PickleKey: "pickle"}.lock(k.Public, user, "OTHER")
	if err != nil {
		t.Fatal(err)
	}
	sess.Locked = map[string][]byte{k.ID: locked}
	if err := svc.writeSession(sess); err != nil {
		t.Fatal(err)
	}
	status := func() KeyInfo { return svc.Status(t.Context(), user).Keys[0] }
	if s := status(); !s.Encrypted || s.Problem != "" {
		t.Errorf("before use: %+v", s)
	}
	open := func(k Key, want error) {
		t.Helper()
		a, release, err := svc.account(t.Context(), k)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if _, err := a.decrypt(t.Context(), nil); err != want {
			t.Errorf("reading an encrypted message: %v, want %v", err, want)
		}
	}
	open(k, errKeyStuck)
	if s := status(); s.Encrypted || s.Problem != errKeyStuck.Error() {
		t.Errorf("after use: %+v", s)
	}
	// An app whose sign-in carries no seed isn't the key's fault.
	app := k
	app.seed = nil
	open(app, errSignInAgain)
	if s := status(); !s.Encrypted || s.Problem != errSignInAgain.Error() {
		t.Errorf("after the app's use: %+v", s)
	}
	if err := svc.DeleteKey(t.Context(), user, k.ID); err != nil {
		t.Fatal(err)
	}
	if svc.stuckKey(k.ID) != nil {
		t.Error("the problem outlived its key")
	}
}

// Keys from before chats were locked go, with their sessions.
func TestOldKeysGo(t *testing.T) {
	svc := testService(t)
	svc.CreateKey(t.Context(), "@a:example.com", "k", true)
	svc.CreateKey(t.Context(), "@b:example.com", "k", true)
	svc.store.update(func(s *stateFile) error { s.Keys[0].Public = nil; return nil })
	svc.Refresh(t.Context())
	if u := svc.Users(); len(u) != 1 || u[0] != "@b:example.com" {
		t.Errorf("left: %v", u)
	}
	if _, err := svc.readSession("@a:example.com"); err == nil {
		t.Error("the old session is still there")
	}
}

// Nothing is left on a person's account: what couldn't be signed out, or was
// cut off halfway, is signed out later.
func TestSignOutLater(t *testing.T) {
	svc := testService(t)
	b := svc.backend.(*fakeBackend)
	const user = "@a:example.com"
	svc.CreateKey(t.Context(), user, "k", true)
	cur, _ := svc.readSession(user)
	svc.noteSignOut(cur) // finished, but the note stayed
	svc.noteSignOut(session{User: user, DeviceID: "CUTOFF", Token: "syt_y"})
	svc.trying["BUSY"] = true
	svc.noteSignOut(session{User: user, DeviceID: "BUSY", Token: "syt_z"})
	left := func() (names []string) {
		files, _ := filepath.Glob(svc.signOutPath("*"))
		for _, f := range files {
			names = append(names, filepath.Base(f))
		}
		return names
	}
	svc.Refresh(t.Context())
	if l := left(); b.ended != 1 || len(l) != 1 || l[0] != "BUSY.json" {
		t.Errorf("signed out %d, left %v", b.ended, l)
	}

	b.err = errors.New("not up yet")
	if err := svc.DeleteKey(t.Context(), user, svc.store.keysOf(user)[0].ID); err != nil {
		t.Fatal(err)
	}
	svc.Refresh(t.Context())
	if len(left()) != 2 {
		t.Errorf("forgot the device: %v", left())
	}
	b.err = nil
	svc.Refresh(t.Context())
	if l := left(); b.ended != 2 || len(l) != 1 {
		t.Errorf("signed out %d, left %v", b.ended, l)
	}
}

// Chats aren't locked under a request that's still at work.
func TestCloseWaits(t *testing.T) {
	svc := testService(t)
	a := &account{}
	svc.accounts["@a:example.com"] = a
	a.using.Add(1)
	closed := make(chan struct{})
	go func() { svc.closeAccount("@a:example.com"); close(closed) }()
	select {
	case <-closed:
		t.Fatal("closed while in use")
	case <-time.After(50 * time.Millisecond):
	}
	a.using.Done()
	<-closed

	svc.accounts["@a:example.com"] = &account{used: time.Now()}
	svc.Refresh(t.Context())
	if svc.accounts["@a:example.com"] == nil {
		t.Error("closed right after use")
	}
	svc.accounts["@a:example.com"].used = time.Now().Add(-idleAfter - time.Second)
	svc.Refresh(t.Context())
	if svc.accounts["@a:example.com"] != nil {
		t.Error("still open")
	}
}
