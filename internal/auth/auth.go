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
	"os"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/settings"
	"golang.org/x/crypto/bcrypt"
)

// MinPassword is the shortest admin password, in characters.
const MinPassword = 10

type Auth struct {
	store     *settings.Store
	tokenPath string

	mu       sync.Mutex
	failures map[string][]time.Time

	sessionsPath string
	sessMu       sync.Mutex
	sessions     map[string]session // by the token's hash
}

func New(store *settings.Store, dataDir string) *Auth {
	a := &Auth{store: store, tokenPath: dataDir + "/setup-token", failures: map[string][]time.Time{}, sessionsPath: dataDir + "/sessions.json"}
	a.loadSessions()
	return a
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

const (
	maxFailures   = 10
	failureWindow = 15 * time.Minute
)

// Attempt counts one try at signing in against key: what is being tried and
// where it comes from (see From), such as "admin 192.168.1.5". Each sign-in has
// its own count, so guessing at one never locks another. It returns false
// once there were 10 failures in 15 minutes. Counting before the password
// is checked stops a burst of tries from slipping through together; Succeed
// takes a good one back.
func (a *Auth) Attempt(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if len(a.failures) > 10000 {
		for k, ts := range a.failures {
			if now.Sub(ts[len(ts)-1]) >= failureWindow {
				delete(a.failures, k)
			}
		}
	}
	var recent []time.Time
	for _, t := range a.failures[key] {
		if now.Sub(t) < failureWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) >= maxFailures {
		a.failures[key] = recent
		return false
	}
	a.failures[key] = append(recent, now)
	return true
}

// Succeed takes back the attempt that turned out fine.
func (a *Auth) Succeed(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ts := a.failures[key]; len(ts) > 1 {
		a.failures[key] = ts[:len(ts)-1]
	} else {
		delete(a.failures, key)
	}
}

// CheckPassword verifies the admin password, with failures counted per from
// (see From).
func (a *Auth) CheckPassword(from, pw string) error {
	key := "admin " + from
	if !a.Attempt(key) {
		return ErrTooMany
	}
	hash := a.store.Get().Admin.PasswordHash
	if hash == "" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) != nil {
		return errors.New("wrong password")
	}
	a.Succeed(key)
	return nil
}

func (a *Auth) sign(msg string) string {
	key := a.store.Get().Secrets.SessionKey + a.store.Get().Admin.PasswordHash
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Sign returns an HMAC of msg under the session key and the admin password's
// hash, so a new password ends everything signed before it. It's for short-lived
// values like the OAuth state cookie.
func (a *Auth) Sign(msg string) string { return a.sign(msg) }
