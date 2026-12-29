package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
)

// Admins can sign in to Honeycomb with their Matrix account through MAS,
// as a normal OAuth 2.0 authorization code flow with PKCE. Honeycomb is a
// confidential client in MAS's config. This is an extra way in: the local
// root admin password (package auth) always works and never depends on MAS.

const oauthCookie = "honeycomb_oauth"

// masLoginReady reports whether admins can sign in through MAS.
func masLoginReady(st settings.Settings) bool {
	return st.Auth.Enabled && st.Auth.HoneycombURL != "" && st.Auth.Secrets.ClientID != "" && st.AdminUser != ""
}

// portalMASReady reports whether anyone can sign in to the portal through MAS.
func portalMASReady(st settings.Settings) bool {
	return st.Auth.Enabled && st.Auth.HoneycombURL != "" && st.Auth.Secrets.ClientID != ""
}

func redirectURI(st settings.Settings) string {
	return strings.TrimSuffix(st.Auth.HoneycombURL, "/") + "/" + render.HoneycombRedirectPath
}

type oauthState struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Exp      int64  `json:"e"`
}

// masLogin starts the flow: a signed cookie remembers state and the PKCE
// verifier, then the browser goes to MAS.
func (s *Server) masLogin(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	if !portalMASReady(st) {
		http.Error(w, "Signing in with your Matrix account isn't set up. Use the admin password.", http.StatusNotFound)
		return
	}
	os := oauthState{State: settings.RandomString(32), Verifier: settings.RandomString(64), Exp: time.Now().Add(10 * time.Minute).Unix()}
	raw, _ := json.Marshal(os)
	val := base64.RawURLEncoding.EncodeToString(raw)
	http.SetCookie(w, &http.Cookie{
		Name:  oauthCookie,
		Value: val + "." + s.Auth.Sign("oauth:"+val),
		Path:  "/api/auth/callback",
		// Lax, because MAS sends the browser back with a cross-site redirect.
		SameSite: http.SameSiteLaxMode,
		HttpOnly: true,
		Secure:   strings.HasPrefix(st.Auth.HoneycombURL, "https:"),
		MaxAge:   600,
	})
	challenge := sha256.Sum256([]byte(os.Verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {st.Auth.Secrets.ClientID},
		"redirect_uri":          {redirectURI(st)},
		"scope":                 {"openid"},
		"state":                 {os.State},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, strings.TrimSuffix(st.Auth.PublicURL, "/")+"/authorize?"+q.Encode(), http.StatusFound)
}

var masClient = &http.Client{Timeout: 15 * time.Second}

// masEndpoint is where Honeycomb talks to MAS directly over the Docker network.
var masEndpoint = render.MASEndpoint

func (s *Server) masCallback(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	fail := func(code int, msg string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Honeycomb</title><body style="font-family:system-ui;background:#16121f;color:#f3eefb;max-width:560px;margin:60px auto;padding:0 20px"><h1>Couldn't sign you in</h1><p>%s</p><p><a style="color:#ffd15c" href="/">Back to Honeycomb</a></p>`, html.EscapeString(msg))
	}
	if !portalMASReady(st) {
		fail(http.StatusNotFound, "Signing in with your Matrix account isn't set up.")
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		fail(http.StatusForbidden, "MAS said: "+e+" "+r.URL.Query().Get("error_description"))
		return
	}
	os, err := s.readOAuthCookie(r)
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Path: "/api/auth/callback", MaxAge: -1})
	if err != nil {
		fail(http.StatusBadRequest, err.Error()+" Open Honeycomb at "+st.Auth.HoneycombURL+" and try again.")
		return
	}
	if !hmac.Equal([]byte(r.URL.Query().Get("state")), []byte(os.State)) {
		fail(http.StatusBadRequest, "The sign-in didn't match the one this browser started. Try again.")
		return
	}
	user, subject, err := s.masUser(r, st, r.URL.Query().Get("code"), os.Verifier)
	if err != nil {
		fail(http.StatusBadGateway, err.Error())
		return
	}
	// The linked Matrix account gets the admin side; everyone else gets
	// their own portal and nothing more. The name alone isn't enough: the
	// first time, the portal asks for the admin password (linkAdmin).
	if st.AdminUser != "" && user == st.AdminUser && subject != "" && user == st.Admin.MatrixUser && subject == st.Admin.MatrixSubject {
		s.Auth.IssueSession(w, r, user)
		s.signIn(r, user, "Matrix account, admin side", audit.OK)
	} else {
		s.Auth.IssueUserSession(w, r, user, subject)
		s.signIn(r, user, "Matrix account, My account", audit.OK)
	}
	// A same-site page hop, so the browser sends the SameSite=Strict
	// session cookie on the next request.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=/"><title>Honeycomb</title><a href="/">Continue to Honeycomb</a>`)
}

// canLinkAdmin reports whether the portal's user has the admin's Matrix ID
// but isn't linked to the admin side yet.
func (s *Server) canLinkAdmin(r *http.Request, st settings.Settings) bool {
	return st.AdminUser != "" && s.Auth.User(r) == st.AdminUser && s.Auth.Subject(r) != "" && !s.Auth.Authenticated(r)
}

// linkAdmin lets the signed-in Matrix account open the admin side from now
// on, given the admin password.
func (s *Server) linkAdmin(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	if !s.canLinkAdmin(r, st) {
		writeErr(w, http.StatusForbidden, errors.New("sign in with the Matrix account set as Honeycomb's admin first"))
		return
	}
	var req struct{ Password string }
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !s.checkAdminPassword(w, r, req.Password) {
		return
	}
	user, subject := s.Auth.User(r), s.Auth.Subject(r)
	if _, err := s.Settings.Update(func(cur *settings.Settings) error {
		cur.Admin.MatrixUser, cur.Admin.MatrixSubject = user, subject
		return nil
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.Auth.SignOut(w, r)
	s.Auth.IssueSession(w, r, user)
	s.signIn(r, user, "linked this Matrix account to the admin side", audit.OK)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) readOAuthCookie(r *http.Request) (oauthState, error) {
	var os oauthState
	c, err := r.Cookie(oauthCookie)
	if err != nil {
		return os, errors.New("This browser didn't start a sign-in, or it took longer than 10 minutes.")
	}
	val, sig, ok := strings.Cut(c.Value, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(s.Auth.Sign("oauth:"+val))) {
		return os, errors.New("The sign-in cookie isn't valid.")
	}
	raw, err := base64.RawURLEncoding.DecodeString(val)
	if err != nil || json.Unmarshal(raw, &os) != nil || time.Now().Unix() > os.Exp {
		return os, errors.New("The sign-in took longer than 10 minutes.")
	}
	return os, nil
}

// masUser trades the code for a token and asks MAS who signed in.
func (s *Server) masUser(r *http.Request, st settings.Settings, code, verifier string) (user, subject string, err error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI(st)},
		"code_verifier": {verifier},
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, masEndpoint()+"oauth2/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(url.QueryEscape(st.Auth.Secrets.ClientID), url.QueryEscape(st.Auth.Secrets.ClientSecret))
	resp, err := masClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("Honeycomb couldn't reach MAS: %v", err)
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok)
	if resp.StatusCode != http.StatusOK || tok.AccessToken == "" {
		return "", "", fmt.Errorf("MAS refused the sign-in (HTTP %d): %s %s", resp.StatusCode, tok.Error, tok.Description)
	}
	req, _ = http.NewRequestWithContext(r.Context(), http.MethodGet, masEndpoint()+"oauth2/userinfo", nil)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp, err = masClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("Honeycomb couldn't reach MAS: %v", err)
	}
	defer resp.Body.Close()
	var info struct {
		Username string `json:"username"`
		Subject  string `json:"sub"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil || resp.StatusCode != http.StatusOK || info.Username == "" {
		return "", "", fmt.Errorf("MAS didn't say who signed in (HTTP %d)", resp.StatusCode)
	}
	return "@" + info.Username + ":" + st.ServerName, info.Subject, nil
}
