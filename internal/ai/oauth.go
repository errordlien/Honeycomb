package ai

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/settings"
)

// Some assistants can't be given an API key directly: ChatGPT and most
// Claude plans only sign in with OAuth. For them Honeycomb is a small OAuth
// server whose sign-in page asks for the person's API key. The app gets
// short-lived tokens tied to that key, and never sees the key itself.

const codeTTL = 5 * time.Minute

type authCode struct {
	keyID, clientID, app, redirect, challenge string
	seed                                      []byte
	until                                     time.Time
}

type oauthServer struct {
	svc  *Service
	sign func(string) string

	mu    sync.Mutex
	codes map[string]authCode
}

// client is an app that registered itself. Everything about it is inside
// its signed client ID, so strangers registering costs no storage.
type client struct {
	Name      string   `json:"n"`
	Redirects []string `json:"r"`
}

func (o *oauthServer) clientID(c client) string {
	raw, _ := json.Marshal(c)
	body := base64.RawURLEncoding.EncodeToString(raw)
	return body + "." + o.sign("ai-client:"+body)
}

func (o *oauthServer) client(clientID string) (client, bool) {
	var c client
	body, sig, ok := strings.Cut(clientID, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(o.sign("ai-client:"+body))) {
		return c, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	return c, err == nil && json.Unmarshal(raw, &c) == nil
}

func (o *oauthServer) base() string { return o.svc.settings.Get().AI.Base() }

func publicJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, code int, kind, desc string) {
	publicJSON(w, code, map[string]string{"error": kind, "error_description": desc})
}

func (o *oauthServer) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	publicJSON(w, http.StatusOK, map[string]any{
		"resource":                 o.base() + "/mcp",
		"authorization_servers":    []string{o.base()},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Honeycomb chats",
	})
}

func (o *oauthServer) serverMetadata(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	b := o.base()
	publicJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         b,
		"authorization_endpoint":                         b + "/oauth/authorize",
		"token_endpoint":                                 b + "/oauth/token",
		"registration_endpoint":                          b + "/oauth/register",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"code_challenge_methods_supported":               []string{"S256"},
		"authorization_response_iss_parameter_supported": true,
	})
}

// redirectHostRe keeps anything out of a host that would mean something in
// the page's security policy.
var redirectHostRe = regexp.MustCompile(`^([a-zA-Z0-9._-]+|\[[0-9a-fA-F:]+\])(:[0-9]{1,5})?$`)

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// checkRedirect allows https addresses, and http on the person's own
// computer for desktop apps.
func checkRedirect(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || len(raw) > 500 {
		return errors.New("redirect_uris must be full addresses")
	}
	if !redirectHostRe.MatchString(u.Host) {
		return errors.New("redirect_uris have a host that isn't valid")
	}
	if u.Scheme == "https" || (u.Scheme == "http" && loopback(u.Hostname())) {
		return nil
	}
	return errors.New("redirect_uris must be https, or http on localhost")
}

// allowsRedirect matches exactly, except that a desktop app may use any
// port on its own computer (RFC 8252).
func (c client) allowsRedirect(raw string) bool {
	if checkRedirect(raw) != nil {
		return false
	}
	return slices.ContainsFunc(c.Redirects, func(known string) bool {
		if known == raw {
			return true
		}
		a, err1 := url.Parse(known)
		b, err2 := url.Parse(raw)
		return err1 == nil && err2 == nil && a.Scheme == "http" && b.Scheme == "http" && loopback(a.Hostname()) &&
			a.Hostname() == b.Hostname() && a.Path == b.Path && a.RawQuery == b.RawQuery
	})
}

func (o *oauthServer) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string   `json:"client_name"`
		Redirects []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "send JSON")
		return
	}
	if len(req.Redirects) == 0 || len(req.Redirects) > 5 {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "give one to five redirect_uris")
		return
	}
	for _, u := range req.Redirects {
		if err := checkRedirect(u); err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return
		}
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "An app"
	}
	c := client{Name: shorten(name, 60), Redirects: req.Redirects}
	publicJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  o.clientID(c),
		"client_id_issued_at":        time.Now().Unix(),
		"client_name":                c.Name,
		"redirect_uris":              c.Redirects,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

var authorizePage = template.Must(template.New("authorize").Parse(`<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Connect to your chats</title>
<style>
body{font-family:system-ui,sans-serif;background:#16121f;color:#f3eefb;margin:0;line-height:1.5}
main{max-width:460px;margin:8vh auto;padding:28px;background:#231d33;border:1px solid #3a3252;border-radius:12px}
h1{font-size:1.4rem;margin:0 0 .6em}.muted{color:#a99fbf;font-size:14px}.bad{color:#ff6b6b}
label{display:block;font-weight:600;margin:18px 0 4px}
input{font:inherit;width:100%;box-sizing:border-box;padding:10px 12px;border-radius:8px;border:1px solid #3a3252;background:#16121f;color:inherit}
button{font:inherit;font-weight:600;margin-top:16px;padding:10px 18px;border:0;border-radius:8px;background:#ffa81e;color:#1b1300;cursor:pointer}
</style>
<main>
{{if .Fatal}}<h1>Can't connect this app</h1><p>{{.Fatal}}</p>{{else}}
<h1>Connect {{.App}} to your chats?</h1>
<p>It will be able to read your chats and, if your key allows it, send messages as you. After this it goes to <strong>{{.Host}}</strong>. If you didn't start this from an app you trust, close this page.</p>
<form method="post" action="{{.Action}}">
{{range $k, $v := .Params}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<label for="key">Your Honeycomb API key</label>
<input id="key" name="api_key" type="password" autocomplete="off" autofocus required placeholder="hny_…">
{{if .Error}}<p class="bad">{{.Error}}</p>{{end}}
<button>Connect</button>
</form>
<p class="muted">Make a key under AI access on Honeycomb's My account page. The app doesn't see the key, and deleting the key there disconnects the app.</p>
{{end}}</main></html>`))

type authorizeView struct {
	Fatal, App, Host, Error, Action string
	Params                          map[string]string
}

func (o *oauthServer) authorize(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	show := func(code int, v authorizeView, formAction string) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		// Browsers apply form-action to the redirect after the form too.
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"+formAction)
		w.WriteHeader(code)
		authorizePage.Execute(w, v)
	}
	if err := r.ParseForm(); err != nil {
		show(http.StatusBadRequest, authorizeView{Fatal: "The request couldn't be read."}, "")
		return
	}
	c, ok := o.client(r.Form.Get("client_id"))
	if !ok {
		show(http.StatusBadRequest, authorizeView{Fatal: "The app isn't registered here. Remove the connection in the app and add it again."}, "")
		return
	}
	redirect := r.Form.Get("redirect_uri")
	if redirect == "" && len(c.Redirects) == 1 {
		redirect = c.Redirects[0]
	}
	if !c.allowsRedirect(redirect) {
		show(http.StatusBadRequest, authorizeView{Fatal: "The app asked to go back to an address it didn't register."}, "")
		return
	}
	back, _ := url.Parse(redirect)
	answer := func(v url.Values) {
		q := back.Query()
		for k := range v {
			q.Set(k, v.Get(k))
		}
		if st := r.Form.Get("state"); st != "" {
			q.Set("state", st)
		}
		q.Set("iss", o.base())
		back.RawQuery = q.Encode()
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, back.String(), http.StatusSeeOther)
	}
	// Anyone can register an app, so nobody is sent to its address before
	// they've agreed; mistakes in the request are shown here instead.
	wrong := func(why string) {
		show(http.StatusBadRequest, authorizeView{Fatal: "The app's request isn't right: " + why + "."}, "")
	}
	challenge := r.Form.Get("code_challenge")
	switch {
	case r.Form.Get("response_type") != "code":
		wrong("it has to ask for a code")
		return
	case r.Form.Get("code_challenge_method") != "S256" || len(challenge) != 43:
		wrong("it has to use PKCE with S256")
		return
	case !o.rightResource(r.Form.Get("resource")):
		wrong("it's for another server")
		return
	}
	view := authorizeView{App: c.Name, Host: back.Host, Action: o.svc.settings.Get().AI.Path() + "/oauth/authorize", Params: map[string]string{}}
	for _, p := range []string{"client_id", "redirect_uri", "response_type", "state", "code_challenge", "code_challenge_method", "resource"} {
		if v := r.Form.Get(p); v != "" {
			view.Params[p] = v
		}
	}
	origin := " " + back.Scheme + "://" + back.Host
	if strings.Contains(back.Host, "[") {
		// Browsers can't parse IPv6 hosts in a policy, and would block the
		// way back to the app.
		origin = " " + back.Scheme + ":"
	}
	if r.Method != http.MethodPost {
		show(http.StatusOK, view, origin)
		return
	}
	secret := strings.TrimSpace(r.PostForm.Get("api_key"))
	key, err := o.svc.store.lookup(secret)
	if err != nil || !strings.HasPrefix(secret, keyPrefix) {
		view.Error = "That isn't one of your API keys. Check that you copied all of it."
		show(http.StatusUnauthorized, view, origin)
		return
	}
	code := settings.RandomString(43)
	o.dropExpired()
	o.mu.Lock()
	o.codes[hash(code)] = authCode{keyID: key.ID, seed: key.seed, clientID: r.Form.Get("client_id"), app: c.Name, redirect: redirect, challenge: challenge, until: time.Now().Add(codeTTL)}
	o.mu.Unlock()
	o.svc.Audit.AddLimited(audit.Entry{Who: key.User, Action: "connected an assistant", On: c.Name, Detail: "key " + key.Name, Result: audit.OK})
	answer(url.Values{"code": {code}})
}

func (o *oauthServer) dropExpired() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, v := range o.codes {
		if time.Now().After(v.until) {
			delete(o.codes, k)
		}
	}
}

func (o *oauthServer) rightResource(res string) bool {
	res = strings.TrimSuffix(res, "/")
	return res == "" || res == o.base() || res == o.base()+"/mcp"
}

func (o *oauthServer) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "send a form")
		return
	}
	f := r.PostForm
	clientID := f.Get("client_id")
	if _, ok := o.client(clientID); !ok {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "unknown client_id")
		return
	}
	if !o.rightResource(f.Get("resource")) {
		oauthError(w, http.StatusBadRequest, "invalid_target", "unknown resource")
		return
	}
	var t tokens
	var err error
	switch f.Get("grant_type") {
	case "authorization_code":
		h := hash(f.Get("code"))
		o.mu.Lock()
		c, ok := o.codes[h]
		delete(o.codes, h) // one try only
		o.mu.Unlock()
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		sameRedirect := f.Get("redirect_uri") == c.redirect || f.Get("redirect_uri") == ""
		if !ok || time.Now().After(c.until) || c.clientID != clientID || !sameRedirect ||
			!hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(c.challenge)) {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the code is wrong or expired")
			return
		}
		t, err = o.svc.store.addGrant(c.keyID, c.app, clientID, c.seed)
	case "refresh_token":
		t, err = o.svc.store.refresh(f.Get("refresh_token"), clientID)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "")
		return
	}
	if errors.Is(err, errBadToken) || errors.Is(err, errNoKey) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the API key was deleted or the token expired")
		return
	} else if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "couldn't save the sign-in")
		return
	}
	publicJSON(w, http.StatusOK, map[string]any{
		"access_token": t.access, "token_type": "Bearer", "expires_in": int(accessTTL.Seconds()), "refresh_token": t.refresh,
	})
}
