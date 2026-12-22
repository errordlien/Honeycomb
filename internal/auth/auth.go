// Package auth protects the Honeycomb UI with the local root admin
// password set during setup. It is permanent and never depends on MAS,
// Synapse or an outside provider, so the server can always be fixed even
// when they're down. Before it exists, a one-time setup token printed in
// the container log proves the visitor owns the server. Signing in with a
// Matrix account through MAS (api/masauth.go) is an extra way in, not a
// replacement.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
	"golang.org/x/crypto/bcrypt"
)

const (
	cookieName  = "honeycomb_session"
	sessionTTL  = 7 * 24 * time.Hour
	MinPassword = 10
)

type Auth struct {
	store     *settings.Store
	tokenPath string

	mu       sync.Mutex
	failures map[string][]time.Time
}

func New(store *settings.Store, dataDir string) *Auth {
	return &Auth{store: store, tokenPath: dataDir + "/setup-token", failures: map[string][]time.Time{}}
}

// SetupToken returns the one-time token, creating it on first use. It is
// only valid until an admin password exists.
func (a *Auth) SetupToken() (string, error) {
	data, err := os.ReadFile(a.tokenPath)
	if err == nil && len(strings.TrimSpace(string(data))) > 0 {
		return strings.TrimSpace(string(data)), nil
	}
	tok := settings.RandomString(24)
	return tok, settings.WriteFileAtomic(a.tokenPath, []byte(tok+"\n"), 0o600)
}

// HasAdmin reports whether an admin password has been set.
func (a *Auth) HasAdmin() bool {
	return a.store.Get().Admin.PasswordHash != ""
}

// CheckSetupToken compares in constant time.
func (a *Auth) CheckSetupToken(tok string) bool {
	if a.HasAdmin() {
		return false
	}
	want, err := a.SetupToken()
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(tok)), []byte(want)) == 1
}

// SetPassword stores the admin password and retires the setup token.
func (a *Auth) SetPassword(pw string) error {
	if len(pw) < MinPassword {
		return fmt.Errorf("use at least %d characters", MinPassword)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
	if err != nil {
		return err
	}
	if _, err := a.store.Update(func(s *settings.Settings) error {
		s.Admin.PasswordHash = string(hash)
		return nil
	}); err != nil {
		return err
	}
	os.Remove(a.tokenPath)
	return nil
}

// ErrTooMany is returned while an address is locked out.
var ErrTooMany = errors.New("too many failed attempts; wait 15 minutes")

// Throttled reports whether key (an address) is locked out after 10
// failures in 15 minutes.
func (a *Auth) Throttled(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	recent := a.failures[key][:0]
	for _, t := range a.failures[key] {
		if time.Since(t) < 15*time.Minute {
			recent = append(recent, t)
		}
	}
	a.failures[key] = recent
	return len(recent) >= 10
}

// Fail records a failed attempt for key.
func (a *Auth) Fail(key string) {
	a.mu.Lock()
	a.failures[key] = append(a.failures[key], time.Now())
	a.mu.Unlock()
}

// CheckPassword verifies the admin password, rate limited per address.
func (a *Auth) CheckPassword(remote, pw string) error {
	if a.Throttled(remote) {
		return ErrTooMany
	}
	hash := a.store.Get().Admin.PasswordHash
	if hash == "" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) != nil {
		a.Fail(remote)
		return errors.New("wrong password")
	}
	return nil
}

func (a *Auth) sign(msg string) string {
	key := a.store.Get().Secrets.SessionKey + a.store.Get().Admin.PasswordHash
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// IssueSession sets the session cookie. Changing the password invalidates
// every session, because the hash is part of the signing key.
func (a *Auth) IssueSession(w http.ResponseWriter, r *http.Request) {
	exp := strconv.FormatInt(time.Now().Add(sessionTTL).Unix(), 10)
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    exp + "." + a.sign(exp),
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

func (a *Auth) ClearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
}

// Authenticated reports whether the request carries a valid session.
func (a *Auth) Authenticated(r *http.Request) bool {
	if !a.HasAdmin() {
		return false
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	exp, sig, ok := strings.Cut(c.Value, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(a.sign(exp))) {
		return false
	}
	n, err := strconv.ParseInt(exp, 10, 64)
	return err == nil && time.Now().Unix() < n
}

// Sign returns an HMAC of msg under the session key, for short-lived
// values like the OAuth state cookie.
func (a *Auth) Sign(msg string) string { return a.sign(msg) }

// userCookie is the session of someone who signed in to their own portal
// with their Matrix account. It grants nothing on the admin side.
const userCookie = "honeycomb_user"

// IssueUserSession signs userID into the user portal.
func (a *Auth) IssueUserSession(w http.ResponseWriter, r *http.Request, userID string) {
	exp := strconv.FormatInt(time.Now().Add(sessionTTL).Unix(), 10)
	id := base64.RawURLEncoding.EncodeToString([]byte(userID))
	http.SetCookie(w, &http.Cookie{
		Name:     userCookie,
		Value:    exp + "." + id + "." + a.sign("user|"+exp+"|"+id),
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

// ClearUserSession signs the portal user out.
func (a *Auth) ClearUserSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: userCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
}

// User returns the Matrix ID signed in to the portal, or "".
func (a *Auth) User(r *http.Request) string {
	if !a.HasAdmin() {
		return ""
	}
	c, err := r.Cookie(userCookie)
	if err != nil {
		return ""
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 3 || !hmac.Equal([]byte(parts[2]), []byte(a.sign("user|"+parts[0]+"|"+parts[1]))) {
		return ""
	}
	n, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || time.Now().Unix() >= n {
		return ""
	}
	id, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	return string(id)
}

// FreshSignIn reports whether the session behind r started within d. Things
// that give lasting access ask for this, so an old copied cookie can't.
func (a *Auth) FreshSignIn(r *http.Request, d time.Duration) bool {
	name := cookieName
	if a.User(r) != "" {
		name = userCookie
	} else if !a.Authenticated(r) {
		return false
	}
	c, err := r.Cookie(name)
	if err != nil {
		return false
	}
	// Both cookies start with their expiry, covered by the signature.
	exp, _, _ := strings.Cut(c.Value, ".")
	n, err := strconv.ParseInt(exp, 10, 64)
	return err == nil && time.Until(time.Unix(n, 0)) > sessionTTL-d
}
