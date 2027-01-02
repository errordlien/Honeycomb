package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/sandbox"
	"github.com/errordlien/honeycomb/internal/stack"
)

// Workspaces for chats that work on code: a sandbox that stays between commands.

func (s *Server) workspaceRoutes(mux *http.ServeMux) {
	at := clientPrefix + "/workspace/{session}"
	mux.Handle("POST "+at, s.forTools(s.openWorkspace))
	mux.Handle("DELETE "+at, s.forTools(s.stopWorkspace))
	mux.Handle("POST "+at+"/run", s.forTools(s.runInWorkspace))
	mux.Handle("PUT "+at+"/file", s.forTools(s.putInWorkspace))
	mux.Handle("GET "+at+"/file", s.forTools(s.getFromWorkspace))
	mux.Handle("POST "+at+"/browser", s.forTools(s.previewWorkspace))
}

func (s *Server) workspaceErr(w http.ResponseWriter, err error) {
	status, code, msg := workspaceProblem(err)
	clientErr(w, status, code, msg)
}

func workspaceProblem(err error) (int, string, string) {
	var bad sandbox.BadRequest
	switch {
	case errors.Is(err, sandbox.ErrNoWorkspace):
		return http.StatusNotFound, "M_NOT_FOUND", err.Error()
	case errors.Is(err, sandbox.ErrFull):
		return http.StatusTooManyRequests, "M_LIMIT_EXCEEDED", err.Error()
	case errors.As(err, &bad):
		return http.StatusBadRequest, "M_INVALID_PARAM", bad.Error()
	}
	log.Printf("Sandbox: %v", err)
	return http.StatusInternalServerError, "M_UNKNOWN", "Honeycomb couldn't do that in the workspace. Its log says why"
}

func (s *Server) openWorkspace(w http.ResponseWriter, r *http.Request, user string) {
	if !stack.SandboxReady(s.Settings.Get()) {
		clientErr(w, http.StatusNotFound, "M_UNRECOGNIZED", "this server doesn't run code")
		return
	}
	_, fresh, err := s.Stack.Sandbox.Open(r.Context(), user, r.PathValue("session"))
	if err != nil {
		s.workspaceErr(w, err)
		return
	}
	if fresh {
		s.Audit.AddLimited(audit.Entry{Who: user, From: s.remoteAddr(r), Action: "start a workspace", Result: audit.OK})
	}
	writeJSON(w, http.StatusOK, map[string]bool{"fresh": fresh})
}

// workspace finds the one that's meant, or says that it isn't there.
func (s *Server) workspace(w http.ResponseWriter, r *http.Request, user string) *sandbox.Workspace {
	space, err := s.Stack.Sandbox.Find(user, r.PathValue("session"))
	if err != nil {
		s.workspaceErr(w, err)
		return nil
	}
	return space
}

func (s *Server) stopWorkspace(w http.ResponseWriter, r *http.Request, user string) {
	if space, err := s.Stack.Sandbox.Find(user, r.PathValue("session")); err == nil {
		space.Stop(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// said passes on what a command says, a line of JSON for each piece.
type said struct {
	line func(any) error
	// half is the start of a letter whose rest hasn't come yet.
	half []byte
}

func (o *said) Write(part []byte) (int, error) {
	all := append(o.half, part...)
	cut := len(all)
	for back := 1; back < utf8.UTFMax && back <= len(all); back++ {
		if b := all[len(all)-back]; utf8.RuneStart(b) {
			if !utf8.FullRune(all[len(all)-back:]) {
				cut = len(all) - back
			}
			break
		}
	}
	o.half = append([]byte{}, all[cut:]...)
	if cut == 0 {
		return len(part), nil
	}
	return len(part), o.line(map[string]string{"text": strings.ToValidUTF8(string(all[:cut]), "\uFFFD")})
}

func (s *Server) runInWorkspace(w http.ResponseWriter, r *http.Request, user string) {
	space := s.workspace(w, r, user)
	if space == nil {
		return
	}
	var command sandbox.Command
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&command); err != nil {
		clientErr(w, http.StatusBadRequest, "M_BAD_JSON", "that isn't a command this server understands")
		return
	}
	if len(command.Sites) > 0 && !s.Settings.Get().Tools.SandboxInternet {
		clientErr(w, http.StatusForbidden, "M_FORBIDDEN", "this server doesn't let code use the internet. Its admin can turn that on under AI tools")
		return
	}
	for _, detail := range siteDetails("bash in a workspace", command.Sites) {
		s.Audit.AddLimited(audit.Entry{Who: user, From: s.remoteAddr(r), Action: "run code", Detail: detail, Result: audit.OK})
	}
	conn := http.NewResponseController(w)
	conn.SetReadDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	var mu sync.Mutex
	line := func(what any) error {
		var data []byte
		if what != nil {
			data, _ = json.Marshal(what)
		}
		mu.Lock()
		defer mu.Unlock()
		conn.SetWriteDeadline(time.Now().Add(time.Minute))
		if _, err := w.Write(append(data, '\n')); err != nil {
			return err
		}
		return conn.Flush()
	}
	line(nil)
	done := make(chan struct{})
	var beats sync.WaitGroup
	every := beat
	beats.Go(func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(every):
				line(nil)
			}
		}
	})
	ended, err := space.Run(r.Context(), command, &said{line: line})
	close(done)
	beats.Wait()
	if err != nil {
		if r.Context().Err() == nil {
			_, code, msg := workspaceProblem(err)
			line(map[string]string{"errcode": code, "error": msg})
		}
		return
	}
	line(ended)
}

func (s *Server) putInWorkspace(w http.ResponseWriter, r *http.Request, user string) {
	space := s.workspace(w, r, user)
	if space == nil {
		return
	}
	conn := http.NewResponseController(w)
	body := steady{http.MaxBytesReader(w, r.Body, sandbox.MaxPut), conn, time.Now().Add(transfer)}
	if err := space.Put(r.Context(), r.URL.Query().Get("path"), body); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			clientErr(w, http.StatusRequestEntityTooLarge, "M_TOO_LARGE", "that file is too big for a workspace")
			return
		}
		s.workspaceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// late writes the headers with the first byte, so that a problem before that can
// still have a status of its own.
type lateBody struct {
	w     http.ResponseWriter
	begun bool
}

func (l *lateBody) Write(part []byte) (int, error) {
	if !l.begun {
		l.begun = true
		l.w.Header().Set("Content-Type", "application/octet-stream")
		l.w.Header().Set("Cache-Control", "no-store")
	}
	http.NewResponseController(l.w).SetWriteDeadline(time.Now().Add(time.Minute))
	return l.w.Write(part)
}

func (s *Server) getFromWorkspace(w http.ResponseWriter, r *http.Request, user string) {
	space := s.workspace(w, r, user)
	if space == nil {
		return
	}
	body := &lateBody{w: w}
	err := space.Get(r.Context(), r.URL.Query().Get("path"), body)
	switch {
	case err != nil && !body.begun:
		s.workspaceErr(w, err)
	case err != nil:
		panic(http.ErrAbortHandler) // so it isn't taken for the whole file
	case !body.begun:
		body.Write(nil) // an empty one
	}
}

// previewWorkspace opens a browser with nothing in it that only gets to the
// workspace's own programs, as localhost, and to the sites that were allowed.
func (s *Server) previewWorkspace(w http.ResponseWriter, r *http.Request, user string) {
	if !s.browserOn(w) {
		return
	}
	space := s.workspace(w, r, user)
	if space == nil {
		return
	}
	var about struct {
		Sites []string `json:"sites"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&about); err != nil && !errors.Is(err, io.EOF) {
		clientErr(w, http.StatusBadRequest, "M_BAD_JSON", "that isn't something this server understands")
		return
	}
	sites, err := sandbox.CheckSites(about.Sites)
	if err != nil {
		s.workspaceErr(w, err)
		return
	}
	if len(sites) > 0 && !s.Settings.Get().Tools.SandboxInternet {
		sites = nil
	}
	line, release, err := s.Stack.Browser.Preview(r.Context(), user, space.Window(sites))
	s.passBrowser(w, r, user, "preview an app in a throwaway browser", line, release, err)
}
