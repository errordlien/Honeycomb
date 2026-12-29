package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
)

// Sessions are kept on the server, so signing out, a new password or
// deactivating someone ends them there and then. The cookie is only a random
// token, and the file holds its hash, so reading the file signs nobody in.

const (
	adminCookie = "honeycomb_session"
	// userCookie is the session of someone who signed in to their own
	// portal with their Matrix account. It grants nothing on the admin side.
	userCookie = "honeycomb_user"

	adminTTL = 7 * 24 * time.Hour
	// Short, because Honeycomb can't see a password changed in another app.
	userTTL = 24 * time.Hour
)

type session struct {
	// Kind is the cookie the session belongs to.
	Kind string `json:"kind"`
	// User is the Matrix ID that signed in; empty for the admin password.
	User string `json:"user,omitempty"`
	// Subject is MAS's permanent ID for User.
	Subject string    `json:"subject,omitempty"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	// Admin ties the session to the admin password of the time.
	Admin string `json:"admin"`
}

func hashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

func (a *Auth) loadSessions() {
	a.sessions = map[string]session{}
	data, err := os.ReadFile(a.sessionsPath)
	if err != nil {
		return
	}
	if err := json.Unmarshal(data, &a.sessions); err != nil || a.sessions == nil {
		log.Printf("Starting without saved sign-ins: %v", err)
		a.sessions = map[string]session{}
	}
}

// saveSessions writes the sessions still valid. Call with sessMu held.
func (a *Auth) saveSessions() {
	now := time.Now()
	for k, s := range a.sessions {
		if !now.Before(s.Expires) {
			delete(a.sessions, k)
		}
	}
	data, _ := json.Marshal(a.sessions)
	if err := settings.WriteFileAtomic(a.sessionsPath, data, 0o600); err != nil {
		log.Printf("Couldn't save sign-ins; they end when Honeycomb restarts: %v", err)
	}
}

func (a *Auth) issue(w http.ResponseWriter, r *http.Request, s session, ttl time.Duration) {
	tok := settings.RandomString(43)
	s.Created = time.Now()
	s.Expires = s.Created.Add(ttl)
	s.Admin = a.sign("session")
	a.sessMu.Lock()
	// Signing in again replaces this browser's session.
	if c, err := r.Cookie(s.Kind); err == nil {
		delete(a.sessions, hashToken(c.Value))
	}
	a.sessions[hashToken(tok)] = s
	a.saveSessions()
	a.sessMu.Unlock()
	setCookie(w, r, s.Kind, tok, ttl)
}

func setCookie(w http.ResponseWriter, r *http.Request, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

func (a *Auth) session(r *http.Request, kind string) (session, bool) {
	if !a.HasAdmin() {
		return session{}, false
	}
	c, err := r.Cookie(kind)
	if err != nil {
		return session{}, false
	}
	a.sessMu.Lock()
	s, ok := a.sessions[hashToken(c.Value)]
	a.sessMu.Unlock()
	if !ok || s.Kind != kind || !time.Now().Before(s.Expires) || !hmac.Equal([]byte(s.Admin), []byte(a.sign("session"))) {
		return session{}, false
	}
	return s, true
}

// A browser that signed in before keeps a second cookie that says so. It lets
// nobody in: it only gives that browser its own count of failed tries, so
// strangers who share its address (as everyone behind a reverse proxy does)
// can't lock it out. It counts for the account it was given for alone, or
// signing in to one account would buy tries at another. OWASP calls this a
// device cookie.

const knownTTL = 180 * 24 * time.Hour

func knownCookie(user string) string {
	if user == "" {
		return adminCookie + "_known"
	}
	return userCookie + "_known"
}

// People type their name in any case, and old accounts can have capitals.
func (a *Auth) signKnown(user, val string) string {
	return a.sign("known:" + strings.ToLower(user) + ":" + val)
}

// remember marks this browser as one user has signed in from ("" is the admin).
func (a *Auth) remember(w http.ResponseWriter, r *http.Request, user string) {
	val := fmt.Sprintf("%d.%s", time.Now().Add(knownTTL).Unix(), settings.RandomString(22))
	setCookie(w, r, knownCookie(user), val+"."+a.signKnown(user, val), knownTTL)
}

// From says whose failed tries at user's account a request counts with ("" is
// the admin): this browser's own if user signed in from it before, otherwise
// everybody's at addr.
func (a *Auth) From(r *http.Request, user, addr string) string {
	c, err := r.Cookie(knownCookie(user))
	if err != nil {
		return addr
	}
	i := strings.LastIndexByte(c.Value, '.')
	if i < 0 || !hmac.Equal([]byte(c.Value[i+1:]), []byte(a.signKnown(user, c.Value[:i]))) {
		return addr
	}
	exp, id, _ := strings.Cut(c.Value[:i], ".")
	if until, err := strconv.ParseInt(exp, 10, 64); err != nil || time.Now().Unix() >= until {
		return addr
	}
	return "browser " + id
}

// IssueSession signs the admin in. user is their Matrix ID when they signed
// in with it, and empty for the admin password.
func (a *Auth) IssueSession(w http.ResponseWriter, r *http.Request, user string) {
	a.issue(w, r, session{Kind: adminCookie, User: user}, adminTTL)
	a.remember(w, r, "")
}

// IssueUserSession signs userID into the user portal. subject is MAS's ID
// for them, if they came through MAS.
func (a *Auth) IssueUserSession(w http.ResponseWriter, r *http.Request, userID, subject string) {
	a.issue(w, r, session{Kind: userCookie, User: userID, Subject: subject}, userTTL)
	a.remember(w, r, userID)
}

// SignOut ends this browser's sessions, on the server too.
func (a *Auth) SignOut(w http.ResponseWriter, r *http.Request) {
	a.sessMu.Lock()
	defer a.sessMu.Unlock()
	for _, kind := range []string{adminCookie, userCookie} {
		if c, err := r.Cookie(kind); err == nil {
			delete(a.sessions, hashToken(c.Value))
		}
		http.SetCookie(w, &http.Cookie{Name: kind, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	}
	a.saveSessions()
}

// EndUser ends every session user signed in to with their Matrix account.
func (a *Auth) EndUser(user string) {
	a.end(func(s session) bool { return s.User == user })
}

// EndAdmins ends every admin session.
func (a *Auth) EndAdmins() {
	a.end(func(s session) bool { return s.Kind == adminCookie })
}

func (a *Auth) end(match func(session) bool) {
	a.sessMu.Lock()
	defer a.sessMu.Unlock()
	for k, s := range a.sessions {
		if match(s) {
			delete(a.sessions, k)
		}
	}
	a.saveSessions()
}

// Authenticated reports whether the request carries a valid admin session.
func (a *Auth) Authenticated(r *http.Request) bool {
	_, ok := a.session(r, adminCookie)
	return ok
}

// Admin says who is signed in to the admin side: their Matrix ID, "admin"
// for the admin password, or "" for nobody.
func (a *Auth) Admin(r *http.Request) string {
	s, ok := a.session(r, adminCookie)
	if ok && s.User == "" {
		return "admin"
	}
	return s.User
}

// User returns the Matrix ID signed in to the portal, or "".
func (a *Auth) User(r *http.Request) string {
	s, _ := a.session(r, userCookie)
	return s.User
}

// Subject returns MAS's ID for the portal's user, or "" if they didn't sign
// in through MAS.
func (a *Auth) Subject(r *http.Request) string {
	s, _ := a.session(r, userCookie)
	return s.Subject
}

// FreshSignIn reports whether the session behind r started within d. Things
// that give lasting access ask for this, so an old copied cookie can't.
func (a *Auth) FreshSignIn(r *http.Request, d time.Duration) bool {
	s, ok := a.session(r, userCookie)
	if !ok {
		s, ok = a.session(r, adminCookie)
	}
	return ok && time.Since(s.Created) < d
}
