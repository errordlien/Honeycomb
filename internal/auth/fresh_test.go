package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

func TestFreshSignIn(t *testing.T) {
	st, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := New(st, t.TempDir())
	if err := a.SetPassword("a long test password"); err != nil {
		t.Fatal(err)
	}
	for name, issue := range map[string]func(http.ResponseWriter, *http.Request){
		"admin":  func(w http.ResponseWriter, r *http.Request) { a.IssueSession(w, r, "") },
		"portal": func(w http.ResponseWriter, r *http.Request) { a.IssueUserSession(w, r, "@a:example.com", "") },
	} {
		r, w := httptest.NewRequest("GET", "/", nil), httptest.NewRecorder()
		if a.FreshSignIn(r, time.Hour) {
			t.Errorf("%s: fresh without a session", name)
		}
		issue(w, r)
		for _, c := range w.Result().Cookies() {
			r.AddCookie(c)
		}
		if !a.FreshSignIn(r, time.Hour) {
			t.Errorf("%s: a new session isn't fresh", name)
		}
		if a.FreshSignIn(r, -time.Minute) {
			t.Errorf("%s: an old session is fresh", name)
		}
	}
}
