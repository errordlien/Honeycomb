package stack

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"gopkg.in/yaml.v3"
)

// Users are managed through Synapse's admin API, with Honeycomb's own
// service account. Once sign-in moves to MAS, MAS owns accounts and
// passwords, so creating, locking and password changes go through mas-cli
// instead; Synapse still answers the list and the storage figures.

var synapseClient = &http.Client{Timeout: 30 * time.Second}

// synapseError is an error answer from Synapse.
type synapseError struct {
	Status  int
	Errcode string `json:"errcode"`
	Message string `json:"error"`
}

func (e *synapseError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("Synapse: %s (%s)", e.Message, e.Errcode)
	}
	return fmt.Sprintf("Synapse answered HTTP %d", e.Status)
}

// synapseCall makes one Synapse API request. out may be nil.
func synapseCall(ctx context.Context, method, path, token string, body, out any) error {
	return matrixCall(ctx, synapseURL, method, path, token, body, out)
}

// matrixCall is synapseCall for any base URL, for the sign-in routes MAS
// answers in Synapse's place.
func matrixCall(ctx context.Context, base, method, path, token string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := synapseClient.Do(req)
	if err != nil {
		return fmt.Errorf("couldn't reach the Matrix server: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		e := &synapseError{Status: resp.StatusCode}
		json.Unmarshal(raw, e)
		return e
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func isAuthError(err error) bool {
	var e *synapseError
	return errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden)
}

func (m *Manager) serviceUserID(s settings.Settings) string {
	return "@" + settings.ServiceLocalpart + ":" + s.ServerName
}

// adminToken returns a working Synapse admin token for Honeycomb's service
// account, creating the account or a new token when needed.
func (m *Manager) adminToken(ctx context.Context) (string, error) {
	s := m.settings.Get()
	if tok := s.Secrets.ServiceToken; tok != "" {
		var who struct {
			Name string `json:"name"`
		}
		err := synapseCall(ctx, http.MethodGet, "/_synapse/admin/v2/users/"+url.PathEscape(m.serviceUserID(s)), tok, nil, &who)
		if err == nil {
			return tok, nil
		}
		if !isAuthError(err) {
			return "", err
		}
	}
	tok, err := m.newServiceToken(ctx, s)
	if err != nil {
		return "", fmt.Errorf("getting an admin token for Honeycomb's service account: %w", err)
	}
	_, err = m.settings.Update(func(cur *settings.Settings) error {
		cur.Secrets.ServiceToken = tok
		if cur.Secrets.ServicePassword == "" {
			cur.Secrets.ServicePassword = s.Secrets.ServicePassword
		}
		return nil
	})
	return tok, err
}

var compatTokenRe = regexp.MustCompile(`Compatibility token issued: (\S+)`)

func (m *Manager) newServiceToken(ctx context.Context, s settings.Settings) (string, error) {
	if s.Secrets.ServicePassword == "" {
		s.Secrets.ServicePassword = settings.RandomString(40)
		if _, err := m.settings.Update(func(cur *settings.Settings) error {
			cur.Secrets.ServicePassword = s.Secrets.ServicePassword
			return nil
		}); err != nil {
			return "", err
		}
	}
	if s.Auth.Enabled {
		// MAS owns accounts: register the service user there (an error
		// just means it exists) and issue it an admin compatibility token.
		m.masRun(ctx, s, 2*time.Minute, "manage", "register-user", "-c", render.MASConfigPath, "--yes",
			"--ignore-password-complexity", "-p", s.Secrets.ServicePassword, "-d", "Honeycomb", settings.ServiceLocalpart)
		code, out, err := m.masRun(ctx, s, 2*time.Minute, "manage", "issue-compatibility-token", "-c", render.MASConfigPath,
			"--yes-i-want-to-grant-synapse-admin-privileges", settings.ServiceLocalpart, "HONEYCOMB")
		if err != nil {
			return "", err
		}
		match := compatTokenRe.FindStringSubmatch(out)
		if code != 0 || match == nil {
			return "", fmt.Errorf("mas-cli couldn't issue a token: %s", lastErrorLine(out))
		}
		return match[1], nil
	}
	// Without MAS: register with the shared secret, or log in if the
	// account already exists.
	tok, err := sharedSecretRegister(ctx, s.Secrets.RegistrationSecret, settings.ServiceLocalpart, s.Secrets.ServicePassword, true)
	var se *synapseError
	if errors.As(err, &se) && se.Errcode == "M_USER_IN_USE" {
		return passwordLogin(ctx, settings.ServiceLocalpart, s.Secrets.ServicePassword)
	}
	return tok, err
}

func sharedSecretRegister(ctx context.Context, secret, localpart, password string, admin bool) (string, error) {
	var nonce struct {
		Nonce string `json:"nonce"`
	}
	if err := synapseCall(ctx, http.MethodGet, "/_synapse/admin/v1/register", "", nil, &nonce); err != nil {
		return "", err
	}
	role := "notadmin"
	if admin {
		role = "admin"
	}
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(nonce.Nonce + "\x00" + localpart + "\x00" + password + "\x00" + role))
	var out struct {
		AccessToken string `json:"access_token"`
	}
	err := synapseCall(ctx, http.MethodPost, "/_synapse/admin/v1/register", "", map[string]any{
		"nonce": nonce.Nonce, "username": localpart, "password": password, "admin": admin,
		"displayname": "Honeycomb", "mac": hex.EncodeToString(mac.Sum(nil)),
	}, &out)
	return out.AccessToken, err
}

func passwordLogin(ctx context.Context, localpart, password string) (string, error) {
	var out struct {
		AccessToken string `json:"access_token"`
	}
	err := synapseCall(ctx, http.MethodPost, "/_matrix/client/v3/login", "", map[string]any{
		"type":                        "m.login.password",
		"identifier":                  map[string]any{"type": "m.id.user", "user": localpart},
		"password":                    password,
		"initial_device_display_name": "Honeycomb",
	}, &out)
	return out.AccessToken, err
}

// --- Listing -----------------------------------------------------------------

// User is one row of the Users page.
type User struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"displayName"`
	Admin       bool     `json:"admin"`
	Deactivated bool     `json:"deactivated"`
	Locked      bool     `json:"locked"`
	CreatedAt   int64    `json:"createdAt"`
	MediaBytes  int64    `json:"mediaBytes"`
	MediaCount  int64    `json:"mediaCount"`
	Bridges     []string `json:"bridges"`
	// You marks the Matrix ID set as Honeycomb's admin.
	You bool `json:"you"`
}

// UserList is what the Users page shows.
type UserList struct {
	Users []User `json:"users"`
	// MAS reports whether accounts live in MAS.
	MAS bool `json:"mas"`
	// Note explains anything missing, such as bridge logins that couldn't
	// be read.
	Note string `json:"note,omitempty"`
}

// Users lists the local accounts with their storage and bridge logins.
// The service account and bridge ghosts and bots are left out.
func (m *Manager) Users(ctx context.Context) (UserList, error) {
	s := m.settings.Get()
	tok, err := m.adminToken(ctx)
	if err != nil {
		return UserList{}, err
	}
	hidden := m.hiddenUser(s)
	var users []User
	from := ""
	for range 100 {
		var page struct {
			Users []struct {
				Name        string `json:"name"`
				DisplayName string `json:"displayname"`
				Admin       bool   `json:"admin"`
				Deactivated bool   `json:"deactivated"`
				Locked      bool   `json:"locked"`
				CreationTS  int64  `json:"creation_ts"`
				UserType    string `json:"user_type"`
			} `json:"users"`
			NextToken string `json:"next_token"`
		}
		q := url.Values{"limit": {"500"}, "guests": {"false"}, "deactivated": {"true"}}
		if from != "" {
			q.Set("from", from)
		}
		if err := synapseCall(ctx, http.MethodGet, "/_synapse/admin/v2/users?"+q.Encode(), tok, nil, &page); err != nil {
			return UserList{}, err
		}
		for _, u := range page.Users {
			if hidden(u.Name) || u.UserType == "bot" || u.UserType == "support" {
				continue
			}
			users = append(users, User{ID: u.Name, DisplayName: u.DisplayName, Admin: u.Admin, Deactivated: u.Deactivated,
				Locked: u.Locked, CreatedAt: u.CreationTS, You: u.Name == s.AdminUser, Bridges: []string{}})
		}
		if page.NextToken == "" {
			break
		}
		from = page.NextToken
	}
	media, err := m.mediaByUser(ctx, tok)
	if err == nil {
		for i := range users {
			users[i].MediaBytes, users[i].MediaCount = media[users[i].ID].bytes, media[users[i].ID].count
		}
	}
	list := UserList{Users: users, MAS: s.Auth.Enabled}
	if logins, err := m.bridgeLogins(ctx, s); err != nil {
		list.Note = "Couldn't read bridge logins: " + err.Error()
	} else {
		for i := range users {
			users[i].Bridges = loginLabels(s, logins[users[i].ID])
		}
	}
	sort.Slice(users, func(i, j int) bool { return users[i].ID < users[j].ID })
	if list.Users == nil {
		list.Users = []User{}
	}
	return list, nil
}

// hiddenUser leaves out Honeycomb's service account, the assistant and every bridge's bot
// and ghost users (their namespaces come from the registrations).
func (m *Manager) hiddenUser(s settings.Settings) func(string) bool {
	service := m.serviceUserID(s)
	assistant := ""
	if s.Swarm.Used() {
		assistant = s.SwarmBotID() // also while it's off
	}
	var res []*regexp.Regexp
	if regs, err := m.registrations(s); err == nil {
		for name, data := range regs {
			if name == render.CallsRegistrationFile {
				continue // it claims every user, non-exclusively
			}
			var reg struct {
				Namespaces struct {
					Users []struct {
						Regex     string `yaml:"regex"`
						Exclusive bool   `yaml:"exclusive"`
					} `yaml:"users"`
				} `yaml:"namespaces"`
				Sender string `yaml:"sender_localpart"`
			}
			if yamlUnmarshal(data, &reg) != nil {
				continue
			}
			for _, u := range reg.Namespaces.Users {
				if !u.Exclusive {
					continue // the double-puppet namespace covers real users
				}
				if re, err := regexp.Compile("^(?:" + u.Regex + ")$"); err == nil {
					res = append(res, re)
				}
			}
			if reg.Sender != "" {
				res = append(res, regexp.MustCompile("^"+regexp.QuoteMeta("@"+reg.Sender+":"+s.ServerName)+"$"))
			}
		}
	}
	return func(id string) bool {
		if id == service || id == assistant {
			return true
		}
		for _, re := range res {
			if re.MatchString(id) {
				return true
			}
		}
		return false
	}
}

type mediaUse struct{ bytes, count int64 }

func (m *Manager) mediaByUser(ctx context.Context, tok string) (map[string]mediaUse, error) {
	out := map[string]mediaUse{}
	from := 0
	for range 100 {
		var page struct {
			Users []struct {
				UserID      string `json:"user_id"`
				MediaCount  int64  `json:"media_count"`
				MediaLength int64  `json:"media_length"`
			} `json:"users"`
			NextToken *int `json:"next_token"`
		}
		path := fmt.Sprintf("/_synapse/admin/v1/statistics/users/media?limit=500&from=%d", from)
		if err := synapseCall(ctx, http.MethodGet, path, tok, nil, &page); err != nil {
			return nil, err
		}
		for _, u := range page.Users {
			out[u.UserID] = mediaUse{u.MediaLength, u.MediaCount}
		}
		if page.NextToken == nil {
			break
		}
		from = *page.NextToken
	}
	return out, nil
}

// bridgeLogin is one account a user has logged in to on a bridge.
type bridgeLogin struct{ bridge, remote string }

// bridgeLogins reads every user's logins from each enabled bridge's
// database.
func (m *Manager) bridgeLogins(ctx context.Context, s settings.Settings) (map[string][]bridgeLogin, error) {
	out := map[string][]bridgeLogin{}
	enabled := s.EnabledBridges()
	if len(enabled) == 0 {
		return out, nil
	}
	var sql strings.Builder
	for _, b := range enabled {
		t, _ := bridges.Lookup(b.Type)
		fmt.Fprintf(&sql, "\\c %s\n", databaseOf(b))
		fmt.Fprintf(&sql, "SELECT 'login|%s|' || l.mxid || '|' || l.name FROM (%s) AS l(mxid, name);\n", b.ID, bridges.LoginsSQL(t))
	}
	rows, err := m.psqlQuery(ctx, s, sql.String())
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		f := strings.SplitN(r, "|", 4)
		if len(f) == 4 && f[0] == "login" {
			out[f[2]] = append(out[f[2]], bridgeLogin{f[1], f[3]})
		}
	}
	return out, nil
}

// loginLabels formats logins as "WhatsApp (+61 4…)".
func loginLabels(s settings.Settings, logins []bridgeLogin) []string {
	labels := []string{}
	for _, l := range logins {
		label := l.bridge
		if b, ok := s.Bridge(l.bridge); ok {
			label = bridgeTitle(*b)
		}
		if l.remote != "" {
			label += " (" + l.remote + ")"
		}
		labels = append(labels, label)
	}
	return labels
}

// --- Changes -----------------------------------------------------------------

var localpartRe = regexp.MustCompile(`^[a-z0-9._=/+-]+$`)

// NewUser is the Users page's create form.
type NewUser struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Password    string `json:"password"`
	Admin       bool   `json:"admin"`
}

func (m *Manager) checkLocalpart(s settings.Settings, name string) (string, error) {
	name = strings.TrimPrefix(strings.TrimSpace(strings.ToLower(name)), "@")
	name = strings.TrimSuffix(name, ":"+s.ServerName)
	if name == "" || !localpartRe.MatchString(name) {
		return "", errors.New("usernames can only use a-z, 0-9 and . _ = - / +")
	}
	if name == settings.ServiceLocalpart || m.hiddenUser(s)("@"+name+":"+s.ServerName) {
		return "", fmt.Errorf("%s is reserved", name)
	}
	return name, nil
}

// CreateUser makes a local account with a password.
func (m *Manager) CreateUser(ctx context.Context, u NewUser, log func(string, ...any)) error {
	s := m.settings.Get()
	name, err := m.checkLocalpart(s, u.Username)
	if err != nil {
		return err
	}
	if len(u.Password) < 8 {
		return errors.New("use a password of at least 8 characters")
	}
	id := "@" + name + ":" + s.ServerName
	if s.Auth.Enabled {
		args := []string{"manage", "register-user", "-c", render.MASConfigPath, "--yes", "-p", u.Password, name}
		if u.DisplayName != "" {
			args = append(args, "-d", u.DisplayName)
		}
		if u.Admin {
			args = append(args, "--admin")
		} else {
			args = append(args, "--no-admin")
		}
		if err := m.masStep(ctx, s, log, "Creating "+id+" in MAS", args...); err != nil {
			return err
		}
		log("Created %s. They sign in at %s.", id, s.Auth.PublicURL)
		return nil
	}
	tok, err := m.adminToken(ctx)
	if err != nil {
		return err
	}
	// PUT creates or updates, so make sure we're not overwriting someone.
	if err := synapseCall(ctx, http.MethodGet, "/_synapse/admin/v2/users/"+url.PathEscape(id), tok, nil, nil); err == nil {
		return fmt.Errorf("%s already exists", id)
	}
	body := map[string]any{"password": u.Password, "admin": u.Admin}
	if u.DisplayName != "" {
		body["displayname"] = u.DisplayName
	}
	if err := synapseCall(ctx, http.MethodPut, "/_synapse/admin/v2/users/"+url.PathEscape(id), tok, body, nil); err != nil {
		return err
	}
	log("Created %s.", id)
	return nil
}

// UserAction is one change to an existing user.
type UserAction struct {
	Action   string `json:"action"` // password, admin, deactivate, reactivate
	Password string `json:"password,omitempty"`
	Admin    bool   `json:"admin,omitempty"`
}

// ChangeUser applies an action to a local user.
func (m *Manager) ChangeUser(ctx context.Context, id string, a UserAction, log func(string, ...any)) error {
	s := m.settings.Get()
	name, ok := strings.CutPrefix(id, "@")
	name, ok2 := strings.CutSuffix(name, ":"+s.ServerName)
	if !ok || !ok2 {
		return fmt.Errorf("%s isn't a user on this server", id)
	}
	if _, err := m.checkLocalpart(s, name); err != nil {
		return err
	}
	if id == s.AdminUser && (a.Action == "deactivate" || (a.Action == "admin" && !a.Admin)) {
		return errors.New("that's the Matrix account set as Honeycomb's admin; change it in Settings first")
	}
	if s.Auth.Enabled {
		return m.changeMASUser(ctx, s, id, name, a, log)
	}
	tok, err := m.adminToken(ctx)
	if err != nil {
		return err
	}
	path := "/_synapse/admin/v2/users/" + url.PathEscape(id)
	switch a.Action {
	case "password":
		if len(a.Password) < 8 {
			return errors.New("use a password of at least 8 characters")
		}
		// Signs them out everywhere, so the old password's sessions end.
		err = synapseCall(ctx, http.MethodPost, "/_synapse/admin/v1/reset_password/"+url.PathEscape(id), tok,
			map[string]any{"new_password": a.Password, "logout_devices": true}, nil)
	case "admin":
		err = synapseCall(ctx, http.MethodPut, path, tok, map[string]any{"admin": a.Admin}, nil)
	case "deactivate":
		// Keeps their messages; erase is a separate, later decision.
		err = synapseCall(ctx, http.MethodPost, "/_synapse/admin/v1/deactivate/"+url.PathEscape(id), tok, map[string]any{"erase": false}, nil)
	case "reactivate":
		if len(a.Password) < 8 {
			return errors.New("reactivating needs a new password of at least 8 characters")
		}
		err = synapseCall(ctx, http.MethodPut, path, tok, map[string]any{"deactivated": false, "password": a.Password}, nil)
	default:
		return fmt.Errorf("unknown action %q", a.Action)
	}
	if err == nil {
		log("Done: %s for %s.", a.Action, id)
	}
	return err
}

func (m *Manager) changeMASUser(ctx context.Context, s settings.Settings, id, name string, a UserAction, log func(string, ...any)) error {
	c := render.MASConfigPath
	switch a.Action {
	case "password":
		if len(a.Password) < 8 {
			return errors.New("use a password of at least 8 characters")
		}
		if err := m.masStep(ctx, s, log, "Setting a new password for "+id, "manage", "set-password", "-c", c, name, a.Password); err != nil {
			return err
		}
		return m.masStep(ctx, s, log, "Signing "+id+" out everywhere", "manage", "kill-sessions", "-c", c, name)
	case "admin":
		cmd := "demote-admin"
		if a.Admin {
			cmd = "promote-admin"
		}
		return m.masStep(ctx, s, log, "Changing admin rights for "+id, "manage", cmd, "-c", c, name)
	case "deactivate":
		return m.masStep(ctx, s, log, "Deactivating "+id, "manage", "lock-user", "-c", c, "--deactivate", name)
	case "reactivate":
		if err := m.masStep(ctx, s, log, "Reactivating "+id, "manage", "unlock-user", "-c", c, "--reactivate", name); err != nil {
			return err
		}
		if len(a.Password) >= 8 {
			return m.masStep(ctx, s, log, "Setting a new password for "+id, "manage", "set-password", "-c", c, name, a.Password)
		}
		return nil
	}
	return fmt.Errorf("unknown action %q", a.Action)
}

// Invite is a sign-up token.
type Invite struct {
	Token     string `json:"token"`
	UsesLeft  *int   `json:"usesLeft"`
	ExpiresAt *int64 `json:"expiresAt"`
	Completed int    `json:"completed"`
}

// CreateInvite makes a one-use sign-up token valid for days days (0 = no
// expiry). Sign-up must be open with tokens required for it to be useful.
func (m *Manager) CreateInvite(ctx context.Context, days int) (Invite, error) {
	s := m.settings.Get()
	token := strings.ToUpper(settings.RandomString(4) + "-" + settings.RandomString(4))
	token = strings.NewReplacer("_", "X", "-X", "-").Replace(token)
	inv := Invite{Token: token}
	if days > 0 {
		exp := time.Now().Add(time.Duration(days) * 24 * time.Hour).UnixMilli()
		inv.ExpiresAt = &exp
	}
	if s.Auth.Enabled {
		args := []string{"manage", "issue-user-registration-token", "-c", render.MASConfigPath, "--token=" + token, "--usage-limit", "1"}
		if days > 0 {
			args = append(args, "--expires-in", fmt.Sprint(days*86400))
		}
		code, out, err := m.masRun(ctx, s, 2*time.Minute, args...)
		if err != nil {
			return Invite{}, err
		}
		if code != 0 {
			return Invite{}, fmt.Errorf("mas-cli couldn't create the invite: %s", lastErrorLine(out))
		}
		one := 1
		inv.UsesLeft = &one
		return inv, nil
	}
	tok, err := m.adminToken(ctx)
	if err != nil {
		return Invite{}, err
	}
	body := map[string]any{"token": token, "uses_allowed": 1}
	if inv.ExpiresAt != nil {
		body["expiry_time"] = *inv.ExpiresAt
	}
	var out struct {
		Pending   int `json:"pending"`
		Completed int `json:"completed"`
	}
	if err := synapseCall(ctx, http.MethodPost, "/_synapse/admin/v1/registration_tokens/new", tok, body, &out); err != nil {
		return Invite{}, err
	}
	one := 1
	inv.UsesLeft = &one
	return inv, nil
}

// Invites lists Synapse's sign-up tokens. MAS keeps its own, which mas-cli
// can't list, so this is empty with MAS.
func (m *Manager) Invites(ctx context.Context) ([]Invite, error) {
	s := m.settings.Get()
	if s.Auth.Enabled {
		return []Invite{}, nil
	}
	tok, err := m.adminToken(ctx)
	if err != nil {
		return nil, err
	}
	var out struct {
		Tokens []struct {
			Token       string `json:"token"`
			UsesAllowed *int   `json:"uses_allowed"`
			Pending     int    `json:"pending"`
			Completed   int    `json:"completed"`
			ExpiryTime  *int64 `json:"expiry_time"`
		} `json:"registration_tokens"`
	}
	if err := synapseCall(ctx, http.MethodGet, "/_synapse/admin/v1/registration_tokens?valid=true", tok, nil, &out); err != nil {
		return nil, err
	}
	list := []Invite{}
	for _, t := range out.Tokens {
		inv := Invite{Token: t.Token, ExpiresAt: t.ExpiryTime, Completed: t.Completed}
		if t.UsesAllowed != nil {
			left := *t.UsesAllowed - t.Completed - t.Pending
			inv.UsesLeft = &left
		}
		list = append(list, inv)
	}
	return list, nil
}

// DeleteInvite removes a Synapse sign-up token.
func (m *Manager) DeleteInvite(ctx context.Context, token string) error {
	s := m.settings.Get()
	if s.Auth.Enabled {
		return errors.New("MAS invites can't be removed from Honeycomb yet")
	}
	tok, err := m.adminToken(ctx)
	if err != nil {
		return err
	}
	return synapseCall(ctx, http.MethodDelete, "/_synapse/admin/v1/registration_tokens/"+url.PathEscape(token), tok, nil, nil)
}

func yamlUnmarshal(data []byte, v any) error { return yaml.Unmarshal(data, v) }

func databaseOf(b settings.Bridge) string { return bridges.DatabaseName(b.ID) }

func bridgeTitle(b settings.Bridge) string {
	title := b.Type
	if t, ok := bridges.Lookup(b.Type); ok {
		title = t.Title
	}
	if b.ID != b.Type {
		title += " (" + b.ID + ")"
	}
	return title
}

// psqlQuery runs read-only SQL and returns the output rows. It doesn't
// stop on errors, so one missing table doesn't hide the other results.
func (m *Manager) psqlQuery(ctx context.Context, s settings.Settings, sql string) ([]string, error) {
	code, out, err := m.runOnce(ctx, docker.ContainerSpec{
		Image:      s.Postgres.Image,
		Network:    Network,
		Entrypoint: []string{"sh", "-c", `printf '%s\n' "$SQL" | psql -At -q -h ` + render.PostgresContainer + ` -U ` + render.PostgresUser + ` -d ` + render.PostgresDatabase + ` 2>/dev/null`},
		Env:        []string{"PGPASSWORD=" + s.Postgres.Password, "SQL=" + sql},
		Labels:     map[string]string{docker.ManagedLabel: "true", docker.ServiceLabel: "psql"},
	}, time.Minute)
	if err != nil {
		return nil, err
	}
	if code != 0 && strings.TrimSpace(out) == "" {
		return nil, fmt.Errorf("database query failed (exit %d)", code)
	}
	var rows []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			rows = append(rows, l)
		}
	}
	return rows, nil
}
