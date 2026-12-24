package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/errordlien/honeycomb/internal/alerts"
	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
)

// BridgeLogins asks a bridge for userID's accounts and how each is doing.
func BridgeLogins(ctx context.Context, b settings.Bridge, userID string) ([]alerts.Login, error) {
	t, ok := bridges.Lookup(b.Type)
	if !ok {
		return nil, fmt.Errorf("unknown bridge type %q", b.Type)
	}
	if t.Framework != bridges.BridgeV2 {
		acc, err := oldWhoami(t, func(method, path string, body, out any) error {
			return callOldBridge(ctx, b, method, path, userID, body, out)
		})
		if err != nil || acc == nil {
			return nil, err
		}
		name := acc.name
		if name == "" {
			name = acc.email
		}
		return []alerts.Login{{ID: acc.id, Name: name, State: acc.state()}}, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		bridgeAddress(b.ID)+"/_matrix/provision/v3/whoami?user_id="+url.QueryEscape(userID), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+b.Secrets.Provisioning)
	resp, err := provisionClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the bridge answered %s", resp.Status)
	}
	var who struct {
		Logins []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			StateEvent string `json:"state_event"`
			Reason     string `json:"state_reason"`
			State      struct {
				Message    string `json:"message"`
				UserAction string `json:"user_action"`
			} `json:"state"`
		} `json:"logins"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&who); err != nil {
		return nil, err
	}
	out := []alerts.Login{}
	for _, l := range who.Logins {
		msg := l.State.Message
		if msg == "" {
			msg = l.Reason
		}
		out = append(out, alerts.Login{ID: l.ID, Name: l.Name, State: l.StateEvent, Message: msg, UserAction: l.State.UserAction})
	}
	return out, nil
}

func (s *Server) putAlerts(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On bool `json:"on"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	title := "Turn bridge alerts off"
	if req.On {
		title = "Turn bridge alerts on"
	}
	s.startJob(w, title, func(ctx context.Context, log func(string, ...any)) error {
		return s.Stack.ApplyAlerts(ctx, settings.Alerts{Off: !req.On}, log)
	})
}

// testAlert sends the admin a test, to see it arrive on their phone.
func (s *Server) testAlert(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	if st.AdminUser == "" {
		writeErr(w, http.StatusConflict, errors.New("set your Matrix ID on the Bridges page first; the test goes to that account"))
		return
	}
	if err := s.Alerts.Test(r.Context(), st.AdminUser); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
