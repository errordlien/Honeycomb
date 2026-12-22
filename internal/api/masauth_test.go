package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/auth"
	"github.com/errordlien/honeycomb/internal/settings"
)

func TestMASAdminLogin(t *testing.T) {
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	username, subject := "admin", "01X"
	mas := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			r.ParseForm()
			if r.Form.Get("code") != "good-code" || r.Form.Get("code_verifier") == "" {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
		case "/oauth2/userinfo":
			json.NewEncoder(w).Encode(map[string]string{"sub": subject, "username": username})
		}
	}))
	defer mas.Close()
	old := masEndpoint
	masEndpoint = func() string { return mas.URL + "/" }
	defer func() { masEndpoint = old }()

	store.Update(func(s *settings.Settings) error {
		s.ServerName, s.AdminUser = "tuparker.com", "@admin:tuparker.com"
		s.Auth.Enabled, s.Auth.PublicURL, s.Auth.HoneycombURL = true, "https://auth.tuparker.com/", "https://honeycomb.tuparker.com/"
		s.Auth.Secrets.ClientID, s.Auth.Secrets.ClientSecret = settings.NewULID(), "secret"
		return nil
	})
	a := auth.New(store, dir)
	if err := a.SetPassword("a-long-enough-password"); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Auth: a, Settings: store}
	h := srv.Handler()

	login := func() (*http.Cookie, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/auth/login", nil))
		if rec.Code != http.StatusFound {
			t.Fatalf("login: %d", rec.Code)
		}
		loc, _ := url.Parse(rec.Header().Get("Location"))
		if !strings.HasPrefix(loc.String(), "https://auth.tuparker.com/authorize?") || loc.Query().Get("code_challenge_method") != "S256" ||
			loc.Query().Get("redirect_uri") != "https://honeycomb.tuparker.com/api/auth/callback" {
			t.Fatalf("redirect = %s", loc)
		}
		return rec.Result().Cookies()[0], loc.Query().Get("state")
	}
	callback := func(c *http.Cookie, state, code string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/auth/callback?code="+code+"&state="+url.QueryEscape(state), nil)
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	session := func(rec *httptest.ResponseRecorder) bool {
		for _, c := range rec.Result().Cookies() {
			if c.Name == "honeycomb_session" && c.MaxAge > 0 {
				return true
			}
		}
		return false
	}

	cookie := func(rec *httptest.ResponseRecorder, name string) *http.Cookie {
		for _, c := range rec.Result().Cookies() {
			if c.Name == name && c.MaxAge > 0 {
				return c
			}
		}
		return nil
	}
	link := func(c *http.Cookie, pw string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/auth/link", strings.NewReader(`{"password":"`+pw+`"}`))
		req.Header.Set("Content-Type", "application/json")
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Having the admin's name isn't enough: the account must be linked with
	// the admin password first.
	c, state := login()
	first := callback(c, state, "good-code")
	if first.Code != 200 || session(first) {
		t.Fatalf("an unlinked account got the admin side: %d %s", first.Code, first.Body)
	}
	user := cookie(first, "honeycomb_user")
	if rec := link(nil, "a-long-enough-password"); rec.Code != http.StatusForbidden {
		t.Errorf("linked without a session: %d", rec.Code)
	}
	if rec := link(user, "wrong"); rec.Code != http.StatusUnauthorized || session(rec) {
		t.Errorf("linked with a wrong password: %d", rec.Code)
	}
	if rec := link(user, "a-long-enough-password"); rec.Code != 200 || !session(rec) {
		t.Fatalf("linking failed: %d %s", rec.Code, rec.Body)
	}
	c, state = login()
	if rec := callback(c, state, "good-code"); rec.Code != 200 || !session(rec) {
		t.Fatalf("admin sign-in failed: %d %s", rec.Code, rec.Body)
	}
	// The same name on another MAS account isn't the admin.
	subject = "01Y"
	c, state = login()
	if rec := callback(c, state, "good-code"); session(rec) {
		t.Error("another account with the admin's name got the admin side")
	}
	subject = "01X"
	c, state = login()
	if rec := callback(c, "other-state", "good-code"); rec.Code == 200 || session(rec) {
		t.Error("wrong state accepted")
	}
	_, state = login()
	if rec := callback(nil, state, "good-code"); rec.Code == 200 || session(rec) {
		t.Error("missing cookie accepted")
	}
	// The local root admin password works with MAS unreachable.
	mas.Close()
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"password":"a-long-enough-password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !session(rec) {
		t.Fatalf("admin password refused while MAS is down: %d %s", rec.Code, rec.Body)
	}

	mas = httptest.NewServer(mas.Config.Handler)
	defer mas.Close()
	username, subject = "alice", "01Z"
	c, state = login()
	// Anyone else gets only their own portal, never the admin session.
	rec = callback(c, state, "good-code")
	if session(rec) {
		t.Fatal("non-admin got an admin session")
	}
	portal := false
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == "honeycomb_user" && ck.Value != "" {
			portal = true
			r := httptest.NewRequest("GET", "/api/state", nil)
			r.AddCookie(ck)
			out := httptest.NewRecorder()
			h.ServeHTTP(out, r)
			if !strings.Contains(out.Body.String(), `"user":"@alice:`) || strings.Contains(out.Body.String(), `"authenticated":true`) {
				t.Errorf("portal state = %s", out.Body)
			}
		}
	}
	if !portal {
		t.Error("non-admin didn't get a portal session")
	}
}
