package api

import (
	"net/http"
	"strings"

	"github.com/errordlien/honeycomb/internal/stack"
)

// The client API: what apps such as Nectar use, under /_honeycomb/client/v1
// on the Matrix address (the reverse proxy forwards only this path to
// Honeycomb, never the admin pages). Calls carry the person's own Matrix
// access token, which Synapse vouches for.

const clientPrefix = "/_honeycomb/client/v1"

func (s *Server) clientRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+clientPrefix+"/info", s.clientInfo)
	mux.Handle("GET "+clientPrefix+"/bridges", s.tokenAuthed(s.clientBridges))
	mux.Handle("GET "+clientPrefix+"/bridges/{id}/provision/{path...}", s.tokenAuthed(s.provisionAs))
	mux.Handle("POST "+clientPrefix+"/bridges/{id}/provision/{path...}", s.tokenAuthed(s.provisionAs))
	s.vaultRoutes(mux)
}

// tokenAuthed lets a request through with a valid Matrix access token in
// the Authorization header.
func (s *Server) tokenAuthed(fn func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return s.tokenOnly(func(w http.ResponseWriter, r *http.Request, user string) {
		s.audited(user, false, w, r, func(w http.ResponseWriter) { fn(w, r, user) })
	})
}

// tokenOnly is tokenAuthed without the activity log.
func (s *Server) tokenOnly(fn func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Settings.Get().SetupComplete {
			clientErr(w, http.StatusServiceUnavailable, "M_UNKNOWN", "Honeycomb isn't set up yet")
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			clientErr(w, http.StatusUnauthorized, "M_MISSING_TOKEN", "send your Matrix access token as a Bearer token")
			return
		}
		user, err := s.Stack.UserForToken(r.Context(), tok)
		if err != nil {
			clientErr(w, http.StatusUnauthorized, "M_UNKNOWN_TOKEN", err.Error())
			return
		}
		fn(w, r, user)
	})
}

// clientErr answers in the Matrix error shape, which apps already parse.
func clientErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"errcode": code, "error": msg})
}

func (s *Server) clientInfo(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"name":       "honeycomb",
		"version":    Version,
		"serverName": st.ServerName,
		"ready":      st.SetupComplete,
		// Storage for apps' own encrypted files, by version of its API.
		"store": 1,
	})
}

func (s *Server) clientBridges(w http.ResponseWriter, r *http.Request, user string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"userId":  user,
		"bridges": stack.ClientBridges(s.Settings.Get()),
	})
}
