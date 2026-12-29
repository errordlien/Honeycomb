package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/auth"
)

// The user portal. Anyone with an account on this server can sign in with
// it and manage their own bridges; the admin side stays behind the admin
// session.

// portalUser is who a portal request acts for: the portal session's user,
// or the admin's own Matrix account when the admin is signed in.
func (s *Server) portalUser(r *http.Request) string {
	if u := s.Auth.User(r); u != "" {
		if s.Stack != nil && s.Stack.AccountClosed(r.Context(), u) {
			s.Auth.EndUser(u)
			return ""
		}
		return u
	}
	if s.Auth.Authenticated(r) {
		return s.Settings.Get().AdminUser
	}
	return ""
}

func (s *Server) userAuthed(fn func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := s.portalUser(r)
		if u == "" {
			writeErr(w, http.StatusUnauthorized, errors.New("sign in first"))
			return
		}
		s.audited(u, w, r, func(w http.ResponseWriter) { fn(w, r, u) })
	})
}

// portalLogin checks a Matrix password with Synapse (before MAS). With MAS
// people sign in through /api/auth/login instead.
func (s *Server) portalLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	key := "portal " + s.Auth.From(r, s.matrixID(req.Username), s.remoteAddr(r))
	if !s.Auth.Attempt(key) {
		writeErr(w, http.StatusTooManyRequests, auth.ErrTooMany)
		return
	}
	id, err := s.Stack.CheckMatrixPassword(r.Context(), req.Username, req.Password)
	if err != nil {
		if strings.Contains(err.Error(), "wrong username") {
			// Not the name they typed: people type passwords there by mistake.
			s.signIn(r, "", "Matrix password, My account", audit.Refused)
			writeErr(w, http.StatusUnauthorized, err)
			return
		}
		s.Auth.Succeed(key)
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	s.Auth.Succeed(key)
	s.Auth.IssueUserSession(w, r, id, "")
	s.signIn(r, id, "Matrix password, My account", audit.OK)
	writeJSON(w, http.StatusOK, map[string]string{"user": id})
}

// matrixID is the full Matrix ID for a name typed at the portal's sign-in.
func (s *Server) matrixID(name string) string {
	name = strings.TrimPrefix(strings.TrimSpace(name), "@")
	server := ":" + s.Settings.Get().ServerName
	return "@" + strings.ToLower(strings.TrimSuffix(name, server)) + server
}

func (s *Server) myAccount(w http.ResponseWriter, r *http.Request, user string) {
	acc, err := s.Stack.Account(r.Context(), user)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (s *Server) removeMyDevice(w http.ResponseWriter, r *http.Request, user string) {
	if err := s.Stack.RemoveDevice(r.Context(), user, r.PathValue("device")); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) myProvision(w http.ResponseWriter, r *http.Request, user string) {
	s.provisionAs(w, r, user)
}
