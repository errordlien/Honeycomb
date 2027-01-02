package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/browser"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
)

// A browser of the person's own on this server, part of the client API. The app
// opens a line to it, an answer that doesn't end, on which every line is a
// message from the browser. What the app has to say goes in requests of their
// own. It's two one-way halves rather than a WebSocket because many reverse
// proxies only pass those on when they're told to.

// maxTold is for everything an app says to a browser at once.
const maxTold = 4 << 20

// browserLines are the lines that are open, by a name only their app knows.
type browserLines struct {
	mu   sync.Mutex
	open map[string]*browserLine
}

type browserLine struct {
	user string
	line *websocket.Conn
}

func (s *Server) openBrowser(w http.ResponseWriter, r *http.Request, user string) {
	if !s.browserOn(w) {
		return
	}
	// Swarm on this server brings a key of the person's own, so that what the
	// browser keeps can't be read from the disk.
	key, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Honeycomb-Key"))
	if err != nil || len(key) != 0 && len(key) != 32 {
		clientErr(w, http.StatusBadRequest, "M_INVALID_PARAM", "that key isn't 32 bytes in base64")
		return
	}
	if len(key) == 0 {
		key = nil
	}
	line, release, err := s.Stack.Browser.Connect(r.Context(), user, key)
	s.passBrowser(w, r, user, "use the browser", line, release, err)
}

// openSearch is for looking into one question: a new browser with nothing in it,
// which is thrown away when the line ends.
func (s *Server) openSearch(w http.ResponseWriter, r *http.Request, user string) {
	if !s.browserOn(w) {
		return
	}
	line, release, err := s.Stack.Browser.Search(r.Context(), user)
	s.passBrowser(w, r, user, "search in a throwaway browser", line, release, err)
}

func (s *Server) passBrowser(w http.ResponseWriter, r *http.Request, user, doing string, line *websocket.Conn, release func(), err error) {
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		var bad browser.BadRequest
		if errors.As(err, &bad) {
			clientErr(w, http.StatusTooManyRequests, "M_LIMIT_EXCEEDED", bad.Error())
			return
		}
		log.Printf("Browser: %v", err)
		clientErr(w, http.StatusInternalServerError, "M_UNKNOWN", "Honeycomb couldn't start the browser. Its log says why")
		return
	}
	defer release()
	name := settings.RandomString(32)
	s.browsers.mu.Lock()
	if s.browsers.open == nil {
		s.browsers.open = map[string]*browserLine{}
	}
	s.browsers.open[name] = &browserLine{user, line}
	s.browsers.mu.Unlock()
	defer func() { s.browsers.mu.Lock(); delete(s.browsers.open, name); s.browsers.mu.Unlock() }()
	s.Audit.AddLimited(audit.Entry{Who: user, From: s.remoteAddr(r), Action: doing, Result: audit.OK})

	conn := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // or nginx holds pieces back
	var mu sync.Mutex
	say := func(data []byte) error {
		mu.Lock()
		defer mu.Unlock()
		conn.SetWriteDeadline(time.Now().Add(time.Minute))
		if _, err := w.Write(append(data, '\n')); err != nil {
			return err
		}
		return conn.Flush()
	}
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	if say([]byte(`{"line":"`+name+`"}`)) != nil {
		return
	}
	var beats sync.WaitGroup
	defer beats.Wait() // nothing may write once this has returned
	defer stop()
	every := beat
	beats.Go(func() {
		// An empty line says it's still there.
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
			if say(nil) != nil {
				stop()
				return
			}
		}
	})
	for {
		_, data, err := line.Read(ctx)
		if err != nil {
			return
		}
		// JSON has no bare line breaks inside values, only between them.
		if say(bytes.ReplaceAll(data, []byte("\n"), nil)) != nil {
			return
		}
	}
}

func (s *Server) tellBrowser(w http.ResponseWriter, r *http.Request, user string) {
	s.browsers.mu.Lock()
	to := s.browsers.open[r.PathValue("line")]
	s.browsers.mu.Unlock()
	if to == nil || to.user != user {
		clientErr(w, http.StatusNotFound, "M_NOT_FOUND", "that line to the browser isn't open any more")
		return
	}
	conn := http.NewResponseController(w)
	said, err := io.ReadAll(steady{http.MaxBytesReader(w, r.Body, maxTold), conn, time.Now().Add(time.Minute)})
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		clientErr(w, http.StatusBadRequest, "M_BAD_JSON", "that didn't arrive whole")
		return
	}
	for one := range bytes.Lines(said) {
		if one = bytes.TrimSpace(one); len(one) == 0 {
			continue
		}
		ctx, done := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		err := to.line.Write(ctx, websocket.MessageText, one)
		done()
		if err != nil {
			clientErr(w, http.StatusNotFound, "M_NOT_FOUND", "that line to the browser isn't open any more")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) forgetBrowser(w http.ResponseWriter, r *http.Request, user string) {
	// Even while it's off, as what it kept is still there.
	if err := s.Stack.Browser.Forget(r.Context(), user); err != nil {
		log.Printf("Browser: %v", err)
		clientErr(w, http.StatusInternalServerError, "M_UNKNOWN", "Honeycomb couldn't delete everything. Its log says why")
		return
	}
	s.Audit.AddLimited(audit.Entry{Who: user, From: s.remoteAddr(r), Action: "delete what the browser kept", Result: audit.OK})
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (s *Server) browserOn(w http.ResponseWriter) bool {
	st := s.Settings.Get()
	if !st.Tools.Browser {
		clientErr(w, http.StatusNotFound, "M_UNRECOGNIZED", "this server has no browser. Its admin can turn that on under AI tools")
		return false
	}
	if !stack.BrowserReady(st) {
		clientErr(w, http.StatusServiceUnavailable, "M_UNKNOWN", "this server is still downloading its browser. Try again in a few minutes")
		return false
	}
	return true
}
