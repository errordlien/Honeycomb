package auth

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func newAuth(t *testing.T) (*Auth, *settings.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := New(st, dir)
	if err := a.SetPassword("a long test password"); err != nil {
		t.Fatal(err)
	}
	return a, st, dir
}

func signedIn(issue func(http.ResponseWriter, *http.Request)) *http.Request {
	r, w := httptest.NewRequest("GET", "/", nil), httptest.NewRecorder()
	issue(w, r)
	for _, c := range w.Result().Cookies() {
		r.AddCookie(c)
	}
	return r
}

func TestSessionsEnd(t *testing.T) {
	a, st, dir := newAuth(t)
	admin := func() *http.Request {
		return signedIn(func(w http.ResponseWriter, r *http.Request) { a.IssueSession(w, r, "") })
	}
	user := func(id string) *http.Request {
		return signedIn(func(w http.ResponseWriter, r *http.Request) { a.IssueUserSession(w, r, id, "01X") })
	}

	r := user("@a:example.com")
	if a.User(r) != "@a:example.com" || a.Subject(r) != "01X" || a.Authenticated(r) {
		t.Fatal("a portal session should be just that")
	}
	// Signing out ends the session for a copy of the cookie too.
	a.SignOut(httptest.NewRecorder(), r)
	if a.User(r) != "" {
		t.Error("still signed in after signing out")
	}

	one, two, other := user("@a:example.com"), user("@a:example.com"), user("@b:example.com")
	a.EndUser("@a:example.com")
	if a.User(one) != "" || a.User(two) != "" || a.User(other) == "" {
		t.Error("EndUser should end all of that person's sessions and nobody else's")
	}

	// Sessions survive a restart, and the file doesn't hold the tokens.
	ar := admin()
	raw, err := os.ReadFile(dir + "/sessions.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ar.Cookies() {
		if strings.Contains(string(raw), c.Value) {
			t.Error("the session file holds a token")
		}
	}
	if !New(st, dir).Authenticated(ar) {
		t.Error("signed out by a restart")
	}
	a.EndAdmins()
	if a.Authenticated(ar) || a.User(other) == "" {
		t.Error("EndAdmins should end admin sessions only")
	}

	ar = admin()
	if err := a.SetPassword("another long password"); err != nil {
		t.Fatal(err)
	}
	if a.Authenticated(ar) || a.User(other) != "" {
		t.Error("a new admin password should end every session")
	}
	if a.Authenticated(httptest.NewRequest("GET", "/", nil)) {
		t.Error("signed in without a cookie")
	}
}

// Strangers behind the same proxy can't lock out a browser that signed in before.
func TestKnownBrowser(t *testing.T) {
	a, _, _ := newAuth(t)
	const proxy, ana, bob = "172.18.0.5", "@ana:example.com", "@bob:example.com"
	stranger := httptest.NewRequest("GET", "/", nil)
	admin := signedIn(func(w http.ResponseWriter, r *http.Request) { a.IssueSession(w, r, "") })
	a.SignOut(httptest.NewRecorder(), admin)

	// Attempt is CheckPassword's count without its slow password check.
	for range maxFailures {
		a.Attempt("admin " + a.From(stranger, "", proxy))
	}
	if err := a.CheckPassword(a.From(stranger, "", proxy), "a long test password"); err != ErrTooMany {
		t.Fatalf("strangers: %v", err)
	}
	if err := a.CheckPassword(a.From(admin, "", proxy), "a long test password"); err != nil {
		t.Errorf("the admin's own browser: %v", err)
	}
	// It isn't a way to guess without end either.
	for range maxFailures {
		a.Attempt("admin " + a.From(admin, "", proxy))
	}
	if err := a.CheckPassword(a.From(admin, "", proxy), "a long test password"); err != ErrTooMany {
		t.Errorf("the admin's browser after 10 failures: %v", err)
	}

	// It only counts for the account that signed in.
	r := signedIn(func(w http.ResponseWriter, r *http.Request) { a.IssueUserSession(w, r, ana, "") })
	if a.From(r, ana, proxy) == proxy {
		t.Error("Ana's browser isn't known to be hers")
	}
	if a.From(r, "@Ana:example.com", proxy) == proxy {
		t.Error("it matters how she writes her name")
	}
	if a.From(r, bob, proxy) != proxy || a.From(r, "", proxy) != proxy {
		t.Error("Ana's browser gets extra tries at other accounts")
	}
	forged := httptest.NewRequest("GET", "/", nil)
	for _, v := range []string{"", ".", "x", "99999999999.abc", "99999999999.abc.def"} {
		forged.Header.Set("Cookie", knownCookie("")+"="+v)
		if a.From(forged, "", proxy) != proxy {
			t.Errorf("%q accepted", v)
		}
	}
	val := "1.abc"
	forged.Header.Set("Cookie", knownCookie("")+"="+val+"."+a.signKnown("", val))
	if a.From(forged, "", proxy) != proxy {
		t.Error("an expired cookie counts")
	}
}

func TestAttempts(t *testing.T) {
	a, _, _ := newAuth(t)
	var ok int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			if a.Attempt("portal 1.2.3.4") {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if ok != maxFailures {
		t.Errorf("%d tries at once got through, want %d", ok, maxFailures)
	}
	// Someone locked out of the portal doesn't lock the admin out.
	for range 15 {
		if err := a.CheckPassword("1.2.3.4", "a long test password"); err != nil {
			t.Fatalf("the right password: %v", err)
		}
	}
	for range maxFailures {
		if err := a.CheckPassword("1.2.3.4", "wrong"); err == nil || err == ErrTooMany {
			t.Fatalf("a wrong password: %v", err)
		}
	}
	if err := a.CheckPassword("1.2.3.4", "a long test password"); err != ErrTooMany {
		t.Errorf("after 10 failures: %v", err)
	}
}
