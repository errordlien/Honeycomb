package api

import (
	"errors"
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
	mux.Handle("POST "+clientPrefix+"/swarm", s.tokenOnly(s.linkSwarm))
	s.vaultRoutes(mux)
	s.toolRoutes(mux)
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
			if errors.Is(err, stack.ErrBadToken) {
				clientErr(w, http.StatusUnauthorized, "M_UNKNOWN_TOKEN", err.Error())
			} else {
				// Nothing's wrong with the token, so apps mustn't sign out over it.
				clientErr(w, http.StatusBadGateway, "M_UNKNOWN", "Synapse didn't answer. Try again soon.")
			}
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
		// Storage for apps' own encrypted files, by version of its API. 0 is off.
		"store": on(s.Vault.On()),
		// Tools for the models people chat with, the same way. "office" is the
		// sandbox having what's needed to work on documents, and folders that last
		// from one run to the next.
		"sandbox": on(stack.SandboxReady(st)),
		"office":  on(stack.SandboxReady(st)),
		// "powershell" is the sandbox having PowerShell and Terraform, and
		// "internet" that runs there can be allowed to reach some sites.
		"powershell": on(stack.SandboxReady(st)),
		"internet":   on(stack.SandboxReady(st) && st.Tools.SandboxInternet),
		// "workspace" is a sandbox that stays between commands, and "preview" a
		// browser that shows what runs in there.
		"workspace": on(stack.SandboxReady(st)),
		"preview":   on(stack.SandboxReady(st) && stack.BrowserReady(st)),
		// "windows" is runs having "system": "windows".
		"windows": on(s.Stack.WindowsReady(r.Context())),
		// "windowsDomain" is "windows-domain", which has a test domain too.
		"windowsDomain": on(s.Stack.WindowsDomainReady(r.Context())),
		"search":        on(st.Tools.Search),
		// "browser" is a web browser of the person's own on this server.
		"browser": on(stack.BrowserReady(st)),
		// "searchBrowser" is an empty one for one question, thrown away afterwards.
		"searchBrowser": on(stack.BrowserReady(st)),
		// "swarm" is an assistant that does the work of the Swarm app.
		"swarm": on(st.Swarm.Enabled),
	})
}

func on(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Server) clientBridges(w http.ResponseWriter, r *http.Request, user string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"userId":  user,
		"bridges": stack.ClientBridges(s.Settings.Get()),
	})
}
