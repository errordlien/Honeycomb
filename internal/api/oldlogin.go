package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
)

// Discord and Google Chat are on older mautrix frameworks with login APIs of
// their own. This answers the current API's routes on their behalf, so the
// admin page, the portal and Nectar log in to them like to any other bridge.
// Each has one account per person, and every login is a single step, so nothing
// needs remembering between requests.

type loginSource struct {
	Type         string `json:"type"`
	Name         string `json:"name"`
	CookieDomain string `json:"cookie_domain,omitempty"`
	RequestURL   string `json:"request_url_regex,omitempty"`
}

type loginField struct {
	ID       string        `json:"id"`
	Required bool          `json:"required,omitempty"`
	Sources  []loginSource `json:"sources,omitempty"`
	// For typed-in fields.
	Type        string `json:"type,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type oldFlow struct {
	ID, Name, Description string
	// URL is the page to sign in on, for flows that need something from the
	// browser. Without one, the fields are typed in.
	URL          string
	Instructions string
	Fields       []loginField
	// Path and Body are the bridge's own login request.
	Path string
	Body func(values map[string]string, userAgent string) any
}

func (f oldFlow) kind() string {
	if f.URL == "" {
		return "user_input"
	}
	return "cookies"
}

func (f oldFlow) step() map[string]any {
	st := map[string]any{"login_id": f.ID, "step_id": f.ID, "type": f.kind(), "instructions": f.Instructions}
	if f.URL == "" {
		st["user_input"] = map[string]any{"fields": f.Fields}
	} else {
		st["cookies"] = map[string]any{"url": f.URL, "fields": f.Fields}
	}
	return st
}

func googleCookie(name string) loginField {
	domain := ".google.com"
	if name == "OSID" || name == "COMPASS" {
		domain = "chat.google.com"
	}
	return loginField{ID: strings.ToLower(name), Required: true,
		Sources: []loginSource{{Type: "cookie", Name: name, CookieDomain: domain}}}
}

var oldFlows = map[string][]oldFlow{
	"discord": {
		{
			ID: "token", Name: "Browser session", Description: "Use your own account, signed in at discord.com.",
			URL:          "https://discord.com/channels/@me",
			Instructions: "Copy a request whose address starts with discord.com/api. Honeycomb takes the authorization header from it.",
			Fields: []loginField{{ID: "token", Required: true,
				Sources: []loginSource{{Type: "request_header", Name: "Authorization", RequestURL: `^https://discord\.com/api/`}}}},
			Path: "v1/login/token",
			Body: func(v map[string]string, _ string) any { return map[string]any{"token": v["token"]} },
		},
		{
			ID: "bot", Name: "Bot token", Description: "Use a bot you made in Discord's developer portal, with no risk to your account.",
			Instructions: "In the bot's settings, turn on the server members and message content intents first.",
			Fields:       []loginField{{ID: "token", Type: "token", Name: "Bot token"}},
			Path:         "v1/login/token",
			Body: func(v map[string]string, _ string) any {
				return map[string]any{"token": "Bot " + strings.TrimPrefix(v["token"], "Bot ")}
			},
		},
	},
	"googlechat": {{
		ID: "cookies", Name: "Browser session", Description: "Use your own account, signed in at chat.google.com.",
		URL:          "https://chat.google.com",
		Instructions: "Use a private Firefox window, and close it as soon as you're done: Google replaces the cookies after a few minutes.",
		Fields:       []loginField{googleCookie("COMPASS"), googleCookie("SSID"), googleCookie("SID"), googleCookie("OSID"), googleCookie("HSID")},
		Path:         "v1/login",
		Body: func(v map[string]string, ua string) any {
			return map[string]any{"cookies": v, "user_agent": ua}
		},
	}},
}

// oldAccount is the account a person has logged in with, if any.
type oldAccount struct {
	id, name, email string
	connected       bool
}

func (a oldAccount) state() string {
	if a.connected {
		return "CONNECTED"
	}
	return "TRANSIENT_DISCONNECT"
}

func (s *Server) oldProvision(w http.ResponseWriter, r *http.Request, b settings.Bridge, t bridges.Type, userID string) {
	flows := oldFlows[t.ID]
	call := func(method, path string, body, out any) error {
		return callOldBridge(r.Context(), b, method, path, userID, body, out)
	}
	fail := func(err error) {
		if r.Context().Err() == nil {
			writeErr(w, http.StatusBadGateway, err)
		}
	}
	names := []map[string]string{}
	for _, f := range flows {
		names = append(names, map[string]string{"id": f.ID, "name": f.Name, "description": f.Description})
	}
	w.Header().Set("Cache-Control", "no-store")

	segs := strings.Split(strings.TrimPrefix(r.PathValue("path"), "v3/"), "/")
	switch segs[0] {
	case "whoami", "logins":
		acc, err := oldWhoami(t, call)
		if err != nil {
			fail(err)
			return
		}
		logins, ids := []map[string]any{}, []string{}
		if acc != nil {
			ids = append(ids, acc.id)
			logins = append(logins, map[string]any{
				"id": acc.id, "name": acc.name, "state_event": acc.state(),
				"profile": map[string]string{"name": acc.name, "email": acc.email},
			})
		}
		if segs[0] == "logins" {
			writeJSON(w, http.StatusOK, map[string]any{"login_ids": ids})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"network": map[string]string{"displayname": t.Title}, "login_flows": names, "logins": logins,
		})
	case "logout":
		if err := call(http.MethodPost, "v1/logout", nil, nil); err != nil {
			fail(err)
			return
		}
		s.noteLogin(b.ID, userID, r.Method, r.PathValue("path"))
		writeJSON(w, http.StatusOK, map[string]any{})
	case "login":
		if segs[1] == "flows" {
			writeJSON(w, http.StatusOK, map[string]any{"flows": names})
			return
		}
		if segs[1] == "cancel" {
			writeJSON(w, http.StatusOK, map[string]any{})
			return
		}
		var flow *oldFlow
		for i := range flows {
			if flows[i].ID == segs[2] {
				flow = &flows[i]
			}
		}
		if flow == nil {
			writeErr(w, http.StatusNotFound, errors.New("there's no such way to log in"))
			return
		}
		if segs[1] == "start" {
			writeJSON(w, http.StatusOK, flow.step())
			return
		}
		if segs[3] != flow.ID || segs[4] != flow.kind() {
			writeErr(w, http.StatusBadRequest, errors.New("that isn't this login's step"))
			return
		}
		var in map[string]string
		if err := readJSON(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		values := map[string]string{}
		for _, f := range flow.Fields {
			if values[f.ID] = strings.TrimSpace(in[f.ID]); values[f.ID] == "" {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("%s is missing", f.ID))
				return
			}
		}
		var res struct {
			Status, Error string
		}
		if err := call(http.MethodPost, flow.Path, flow.Body(values, r.UserAgent()), &res); err != nil {
			fail(err)
			return
		}
		if res.Status == "fail" { // Google Chat says so with a 200
			fail(fmt.Errorf("%s didn't accept that: %s", t.Title, res.Error))
			return
		}
		s.noteLogin(b.ID, userID, r.Method, r.PathValue("path"))
		writeJSON(w, http.StatusOK, map[string]any{
			"login_id": flow.ID, "step_id": "complete", "type": "complete", "complete": map[string]any{},
		})
	default:
		writeErr(w, http.StatusNotFound, errors.New("not a login route"))
	}
}

func oldWhoami(t bridges.Type, call func(method, path string, body, out any) error) (*oldAccount, error) {
	if t.ID == "discord" {
		var p struct {
			Discord struct {
				ID        string `json:"id"`
				LoggedIn  bool   `json:"logged_in"`
				Connected bool   `json:"connected"`
			}
		}
		if err := call(http.MethodGet, "v1/ping", nil, &p); err != nil {
			return nil, err
		}
		if !p.Discord.LoggedIn {
			return nil, nil
		}
		id := p.Discord.ID
		if id == "" {
			id = "discord"
		}
		return &oldAccount{id: id, name: "Discord account " + p.Discord.ID, connected: p.Discord.Connected}, nil
	}
	var p struct {
		GoogleChat *struct {
			Name, Email, ID string
			Connected       bool
		} `json:"googlechat"`
	}
	if err := call(http.MethodGet, "v1/whoami", nil, &p); err != nil {
		return nil, err
	}
	if p.GoogleChat == nil {
		return nil, nil
	}
	g := p.GoogleChat
	if g.ID == "" {
		g.ID = "googlechat"
	}
	return &oldAccount{id: g.ID, name: g.Name, email: g.Email, connected: g.Connected}, nil
}

// bridgeAddress is where a bridge's API is, replaced in tests.
var bridgeAddress = bridges.Address

// callOldBridge makes one request to a bridge's own API as userID.
func callOldBridge(ctx context.Context, b settings.Bridge, method, path, userID string, body, out any) error {
	var rd io.Reader
	if method == http.MethodPost {
		data := []byte("{}")
		if body != nil {
			var err error
			if data, err = json.Marshal(body); err != nil {
				return err
			}
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method,
		bridgeAddress(b.ID)+"/_matrix/provision/"+path+"?user_id="+url.QueryEscape(userID), rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+b.Secrets.Provisioning)
	req.Header.Set("Content-Type", "application/json")
	resp, err := provisionClient.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach %s: %w. Check it's running on the Dashboard", stack.BridgeService(b.ID), err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) != nil || e.Error == "" {
			e.Error = "it answered " + resp.Status
		}
		return errors.New(e.Error)
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}
