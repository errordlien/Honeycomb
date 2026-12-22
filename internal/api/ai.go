package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/ai"
	"github.com/errordlien/honeycomb/internal/settings"
)

// Admin side: whether AI access is on, and its address.

func (s *Server) getAI(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	people, keys := s.AI.Counts()
	suggested := ""
	if st.ServerName != "" {
		suggested = "https://ai." + strings.Split(st.ServerName, ":")[0] + "/"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": st.AI.Enabled, "publicUrl": st.AI.PublicURL, "suggestedUrl": suggested,
		"mcpUrl": ai.MCPURL(st), "people": people, "keys": keys,
	})
}

func (s *Server) putAI(w http.ResponseWriter, r *http.Request) {
	var next settings.AI
	if err := readJSON(r, &next); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	next.PublicURL = strings.TrimSpace(next.PublicURL)
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if next.Enabled && next.Host() != "" && strings.EqualFold(next.Host(), host) {
		writeErr(w, http.StatusBadRequest, errors.New("you're using Honeycomb at that address now, and the AI address stops showing this page. Give AI access an address of its own"))
		return
	}
	probe := s.Settings.Get()
	probe.AI = next
	if err := probe.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.startJob(w, "Save AI access settings", func(ctx context.Context, log func(string, ...any)) error {
		if err := s.Stack.ApplyAI(ctx, next, log); err != nil {
			return err
		}
		s.AI.Refresh(ctx)
		if next.Enabled {
			log("AI access is on. Add the AI block from the Proxy page, then people can make API keys on their My account page.")
		}
		return nil
	})
}

// forgetAI deletes everyone's keys and sessions, for an admin who turned AI
// access off for good.
func (s *Server) forgetAI(w http.ResponseWriter, r *http.Request) {
	if s.Settings.Get().AI.Enabled {
		writeErr(w, http.StatusConflict, errors.New("turn AI access off first"))
		return
	}
	s.startJob(w, "Delete all AI keys", func(ctx context.Context, log func(string, ...any)) error {
		for _, u := range s.AI.Users() {
			if err := s.AI.Forget(ctx, u); err != nil {
				log("Warning: %s: %v", u, err)
			}
		}
		log("Deleted every API key and the message keys behind them")
		return nil
	})
}

// Portal side: a person's own keys. The Matrix ID always comes from the
// session, never from the request.

// aiChange is a context for changes that must finish even if the person
// closes the page halfway, such as verifying a device they've published.
func aiChange(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
}

func (s *Server) myAI(w http.ResponseWriter, r *http.Request, user string) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.AI.Status(ctx, user))
}

// recentSignIn guards what gives an assistant lasting access.
func (s *Server) recentSignIn(w http.ResponseWriter, r *http.Request) bool {
	if s.Auth.FreshSignIn(r, 30*time.Minute) {
		return true
	}
	writeErr(w, http.StatusForbidden, errors.New("to keep your chats safe, this needs a recent sign-in. Sign out of Honeycomb, sign in again and do it within 30 minutes"))
	return false
}

func (s *Server) createMyKey(w http.ResponseWriter, r *http.Request, user string) {
	if !s.recentSignIn(w, r) {
		return
	}
	var req struct {
		Name    string `json:"name"`
		CanSend bool   `json:"canSend"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := aiChange(r)
	defer cancel()
	key, err := s.AI.CreateKey(ctx, user, req.Name, req.CanSend)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"key": key})
}

func (s *Server) deleteMyKey(w http.ResponseWriter, r *http.Request, user string) {
	ctx, cancel := aiChange(r)
	defer cancel()
	s.myAIDone(w, s.AI.DeleteKey(ctx, user, r.PathValue("key")))
}

func (s *Server) reconnectMyAI(w http.ResponseWriter, r *http.Request, user string) {
	if !s.recentSignIn(w, r) {
		return
	}
	ctx, cancel := aiChange(r)
	defer cancel()
	s.myAIDone(w, s.AI.Reconnect(ctx, user))
}

func (s *Server) encryptMyAI(w http.ResponseWriter, r *http.Request, user string) {
	if !s.recentSignIn(w, r) {
		return
	}
	var req struct {
		RecoveryKey string `json:"recoveryKey"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := aiChange(r)
	defer cancel()
	s.myAIDone(w, s.AI.EnableEncryption(ctx, user, strings.TrimSpace(req.RecoveryKey)))
}

func (s *Server) myAIDone(w http.ResponseWriter, err error) {
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
