package stack

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
)

// The user portal: people sign in with their own Matrix account (through
// MAS, or with their Matrix password before MAS) and see their storage,
// devices and bridged accounts, and log in to bridges as themselves.

// CheckMatrixPassword signs in to Synapse with a password to prove who
// someone is, then signs that session straight out again. It returns the
// full Matrix ID. Only used before sign-in moves to MAS.
func (m *Manager) CheckMatrixPassword(ctx context.Context, username, password string) (string, error) {
	s := m.settings.Get()
	if s.Auth.Enabled {
		return "", errors.New("sign in with your Matrix account through MAS")
	}
	name := strings.TrimPrefix(strings.TrimSpace(username), "@")
	name = strings.TrimSuffix(name, ":"+s.ServerName)
	if name == "" || password == "" || name == settings.ServiceLocalpart {
		return "", errors.New("wrong username or password")
	}
	var out struct {
		UserID      string `json:"user_id"`
		AccessToken string `json:"access_token"`
	}
	err := synapseCall(ctx, http.MethodPost, "/_matrix/client/v3/login", "", map[string]any{
		"type":                        "m.login.password",
		"identifier":                  map[string]any{"type": "m.id.user", "user": name},
		"password":                    password,
		"initial_device_display_name": "Honeycomb sign-in check",
	}, &out)
	if err != nil {
		var se *synapseError
		if errors.As(err, &se) && (se.Errcode == "M_FORBIDDEN" || se.Errcode == "M_USER_DEACTIVATED" || se.Errcode == "M_INVALID_USERNAME") {
			return "", errors.New("wrong username or password")
		}
		return "", err
	}
	// The check shouldn't leave a device behind.
	_ = synapseCall(context.WithoutCancel(ctx), http.MethodPost, "/_matrix/client/v3/logout", out.AccessToken, map[string]any{}, nil)
	if !strings.HasSuffix(out.UserID, ":"+s.ServerName) {
		return "", errors.New("that account isn't on this server")
	}
	return out.UserID, nil
}

// MyBridge is one bridge on the portal.
type MyBridge struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	LoginHint string   `json:"loginHint"`
	Logins    []string `json:"logins"`
}

// Device is one signed-in app or browser.
type Device struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	LastSeen int64  `json:"lastSeen"`
	LastIP   string `json:"lastIp"`
}

// MyAccount is everything the portal shows its user.
type MyAccount struct {
	UserID      string     `json:"userId"`
	DisplayName string     `json:"displayName"`
	MediaBytes  int64      `json:"mediaBytes"`
	MediaCount  int64      `json:"mediaCount"`
	Bridges     []MyBridge `json:"bridges"`
	Devices     []Device   `json:"devices"`
	// AccountURL is MAS's own account page (password, sessions), when
	// sign-in is in MAS.
	AccountURL string `json:"accountUrl,omitempty"`
	// CanRemoveDevices is false with MAS, where sessions are ended in MAS.
	CanRemoveDevices bool   `json:"canRemoveDevices"`
	Note             string `json:"note,omitempty"`
}

// Account gathers a user's portal page.
func (m *Manager) Account(ctx context.Context, userID string) (MyAccount, error) {
	s := m.settings.Get()
	acc := MyAccount{UserID: userID, Bridges: []MyBridge{}, Devices: []Device{}, CanRemoveDevices: !s.Auth.Enabled}
	if s.Auth.Enabled {
		acc.AccountURL = strings.TrimSuffix(s.Auth.PublicURL, "/") + "/account/"
	}
	tok, err := m.adminToken(ctx)
	if err != nil {
		return acc, err
	}
	var u struct {
		DisplayName string `json:"displayname"`
		Deactivated bool   `json:"deactivated"`
	}
	if err := synapseCall(ctx, http.MethodGet, "/_synapse/admin/v2/users/"+url.PathEscape(userID), tok, nil, &u); err != nil {
		var se *synapseError
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			return acc, fmt.Errorf("there's no account called %s on this server yet. Create it on the Users page", userID)
		}
		return acc, err
	}
	if u.Deactivated {
		return acc, errors.New("this account is deactivated")
	}
	acc.DisplayName = u.DisplayName
	if media, err := m.mediaByUser(ctx, tok); err == nil {
		acc.MediaBytes, acc.MediaCount = media[userID].bytes, media[userID].count
	}
	var devs struct {
		Devices []struct {
			DeviceID    string `json:"device_id"`
			DisplayName string `json:"display_name"`
			LastSeenTS  int64  `json:"last_seen_ts"`
			LastSeenIP  string `json:"last_seen_ip"`
		} `json:"devices"`
	}
	if err := synapseCall(ctx, http.MethodGet, "/_synapse/admin/v2/users/"+url.PathEscape(userID)+"/devices", tok, nil, &devs); err == nil {
		for _, d := range devs.Devices {
			acc.Devices = append(acc.Devices, Device{ID: d.DeviceID, Name: d.DisplayName, LastSeen: d.LastSeenTS, LastIP: d.LastSeenIP})
		}
		sort.Slice(acc.Devices, func(i, j int) bool { return acc.Devices[i].LastSeen > acc.Devices[j].LastSeen })
	}
	logins, err := m.bridgeLogins(ctx, s)
	if err != nil {
		acc.Note = "Couldn't read your bridged accounts: " + err.Error()
	}
	for _, b := range s.EnabledBridges() {
		mb := MyBridge{ID: b.ID, Title: bridgeTitle(b), Logins: []string{}}
		if t, ok := bridges.Lookup(b.Type); ok {
			mb.LoginHint = t.LoginHint
		}
		for _, l := range logins[userID] {
			if l.bridge == b.ID {
				name := l.remote
				if name == "" {
					name = "Connected"
				}
				mb.Logins = append(mb.Logins, name)
			}
		}
		acc.Bridges = append(acc.Bridges, mb)
	}
	return acc, nil
}

// CheckAccount returns an error unless userID is an open account on this server.
func (m *Manager) CheckAccount(ctx context.Context, userID string) error {
	closed, err := m.accountClosed(ctx, userID)
	if err != nil {
		var se *synapseError
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			return fmt.Errorf("there's no account called %s on this server yet. Create it on the Users page first", userID)
		}
		return fmt.Errorf("couldn't check that %s exists: %w", userID, err)
	}
	if closed {
		return fmt.Errorf("%s is deactivated or locked", userID)
	}
	return nil
}

func (m *Manager) accountClosed(ctx context.Context, userID string) (bool, error) {
	tok, err := m.adminToken(ctx)
	if err != nil {
		return false, err
	}
	var u struct {
		Deactivated bool `json:"deactivated"`
		Locked      bool `json:"locked"`
	}
	err = synapseCall(ctx, http.MethodGet, "/_synapse/admin/v2/users/"+url.PathEscape(userID), tok, nil, &u)
	return u.Deactivated || u.Locked, err
}

// closedCache remembers for a minute whether an account was open.
var closedCache = struct {
	sync.Mutex
	m map[string]closedEntry
}{m: map[string]closedEntry{}}

type closedEntry struct {
	closed  bool
	expires time.Time
}

// AccountClosed reports whether userID was deactivated or locked, wherever
// that happened. While Synapse can't be asked, nothing of theirs works
// anyway, so the answer is no.
func (m *Manager) AccountClosed(ctx context.Context, userID string) bool {
	now := time.Now()
	closedCache.Lock()
	e, ok := closedCache.m[userID]
	closedCache.Unlock()
	if ok && now.Before(e.expires) {
		return e.closed
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	closed, err := m.accountClosed(ctx, userID)
	if err != nil {
		return false
	}
	closedCache.Lock()
	defer closedCache.Unlock()
	closedCache.m[userID] = closedEntry{closed: closed, expires: now.Add(time.Minute)}
	return closed
}

// RemoveDevice signs one of the user's devices out (before MAS only).
func (m *Manager) RemoveDevice(ctx context.Context, userID, deviceID string) error {
	if m.settings.Get().Auth.Enabled {
		return errors.New("sign devices out on your account page in MAS")
	}
	tok, err := m.adminToken(ctx)
	if err != nil {
		return err
	}
	return synapseCall(ctx, http.MethodDelete, "/_synapse/admin/v2/users/"+url.PathEscape(userID)+"/devices/"+url.PathEscape(deviceID), tok, nil, nil)
}

// tokenCache remembers which Matrix access tokens Synapse vouched for, so
// apps calling Honeycomb don't cost a whoami each time. Keyed by a hash,
// never the token itself.
var tokenCache = struct {
	sync.Mutex
	m map[[32]byte]tokenEntry
}{m: map[[32]byte]tokenEntry{}}

// tokenFor is how long a token that was signed out can still work here.
const tokenFor = 15 * time.Second

type tokenEntry struct {
	user    string
	expires time.Time
}

// ErrBadToken means Synapse doesn't take the token, rather than that it couldn't be asked.
var ErrBadToken = errors.New("that access token isn't valid")

// UserForToken asks Synapse whose access token this is (which also works
// for tokens from MAS). A page of bridges asks several times in
// a row, so results are kept for tokenFor.
func (m *Manager) UserForToken(ctx context.Context, token string) (string, error) {
	if token == "" {
		return "", errors.New("no access token")
	}
	key := sha256.Sum256([]byte(token))
	now := time.Now()
	tokenCache.Lock()
	if e, ok := tokenCache.m[key]; ok && now.Before(e.expires) {
		tokenCache.Unlock()
		return e.user, nil
	}
	tokenCache.Unlock()

	var out struct {
		UserID  string `json:"user_id"`
		IsGuest bool   `json:"is_guest"`
	}
	if err := synapseCall(ctx, http.MethodGet, "/_matrix/client/v3/account/whoami", token, nil, &out); err != nil {
		var se *synapseError
		if errors.As(err, &se) && se.Status == http.StatusUnauthorized {
			return "", ErrBadToken
		}
		return "", err
	}
	s := m.settings.Get()
	if out.IsGuest || !strings.HasSuffix(out.UserID, ":"+s.ServerName) || strings.HasPrefix(out.UserID, "@"+settings.ServiceLocalpart+":") {
		return "", fmt.Errorf("this account can't use Honeycomb: %w", ErrBadToken)
	}
	tokenCache.Lock()
	defer tokenCache.Unlock()
	if len(tokenCache.m) > 10000 {
		for k, e := range tokenCache.m {
			if now.After(e.expires) {
				delete(tokenCache.m, k)
			}
		}
	}
	tokenCache.m[key] = tokenEntry{user: out.UserID, expires: now.Add(tokenFor)}
	return out.UserID, nil
}

// ClientBridge is one bridge as apps see it.
type ClientBridge struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	LoginHint string `json:"loginHint,omitempty"`
}

// ClientBridges lists the bridges people can log in to.
func ClientBridges(s settings.Settings) []ClientBridge {
	out := []ClientBridge{}
	for _, b := range s.EnabledBridges() {
		cb := ClientBridge{ID: b.ID, Type: b.Type, Title: bridgeTitle(b)}
		if t, ok := bridges.Lookup(b.Type); ok {
			cb.LoginHint = t.LoginHint
		}
		out = append(out, cb)
	}
	return out
}
