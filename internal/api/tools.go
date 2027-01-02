package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/sandbox"
	"github.com/errordlien/honeycomb/internal/stack"
)

// Tools for the models people chat with in their own apps, part of the client
// API: running code and searching the web.

func (s *Server) toolRoutes(mux *http.ServeMux) {
	mux.Handle("POST "+clientPrefix+"/sandbox/run", s.forTools(s.runCode))
	s.workspaceRoutes(mux)
	mux.Handle("GET "+clientPrefix+"/search", s.forTools(s.search))
	mux.Handle("POST "+clientPrefix+"/browser", s.forTools(s.openBrowser))
	mux.Handle("POST "+clientPrefix+"/search/browser", s.forTools(s.openSearch))
	mux.Handle("POST "+clientPrefix+"/browser/{line}", s.forTools(s.tellBrowser))
	mux.Handle("DELETE "+clientPrefix+"/browser", s.forTools(s.forgetBrowser))
}

// forTools is tokenOnly that also takes Swarm's word for whom it works for: the
// work is done there, without anyone's Matrix token.
func (s *Server) forTools(fn func(http.ResponseWriter, *http.Request, string)) http.Handler {
	people := s.tokenOnly(fn)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := r.Header.Get("X-Honeycomb-User")
		if user == "" {
			people.ServeHTTP(w, r)
			return
		}
		if !s.isSwarm(r) || !strings.HasPrefix(user, "@") || !strings.HasSuffix(user, ":"+s.Settings.Get().ServerName) {
			clientErr(w, http.StatusForbidden, "M_FORBIDDEN", "only Swarm can ask for someone else")
			return
		}
		fn(w, r, user)
	})
}

// maxRun is a run's files as base64, its code and some room.
const maxRun = sandbox.MaxFileBytes*4/3 + 4<<20

// beat is how often a waiting app hears that its code is still running.
// Proxies hang up when nothing comes for a minute or so.
var beat = 10 * time.Second

func (s *Server) runCode(w http.ResponseWriter, r *http.Request, user string) {
	if !s.Settings.Get().Tools.Sandbox {
		clientErr(w, http.StatusNotFound, "M_UNRECOGNIZED", "this server doesn't run code")
		return
	}
	var job sandbox.Job
	conn := http.NewResponseController(w)
	body := steady{http.MaxBytesReader(w, r.Body, maxRun), conn, time.Now().Add(transfer)}
	if err := json.NewDecoder(body).Decode(&job); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			clientErr(w, http.StatusRequestEntityTooLarge, "M_TOO_LARGE", "the files are too big to work on here")
		} else {
			clientErr(w, http.StatusBadRequest, "M_BAD_JSON", "that isn't a job this server understands")
		}
		return
	}
	conn.SetReadDeadline(time.Time{})
	if job.OnWindows() && !s.Settings.Get().Tools.SandboxWindows {
		clientErr(w, http.StatusForbidden, "M_FORBIDDEN", "this server has no Windows to run code on. Its admin can turn that on under AI tools")
		return
	}
	if len(job.Sites) > 0 && !s.Settings.Get().Tools.SandboxInternet {
		clientErr(w, http.StatusForbidden, "M_FORBIDDEN", "this server doesn't let code use the internet. Its admin can turn that on under AI tools")
		return
	}

	// Once it starts, the answer is on its way: spaces, which JSON allows in
	// front, and then the result. So a run that fails after that says so in an
	// "error" and not with a status.
	var mu sync.Mutex
	begun, done, every := false, make(chan struct{}), beat
	defer close(done)
	started := func() {
		what := job.Language
		if job.OnWindows() {
			what += " on Windows"
		}
		for _, detail := range siteDetails(what, job.Sites) {
			s.Audit.AddLimited(audit.Entry{Who: user, From: s.remoteAddr(r), Action: "run code", Detail: detail, Result: audit.OK})
		}
		mu.Lock()
		defer mu.Unlock()
		begun = true
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		conn.Flush()
		go func() {
			for {
				select {
				case <-done:
					return
				case <-time.After(every):
				}
				mu.Lock()
				if begun {
					w.Write([]byte(" "))
					conn.Flush()
				}
				mu.Unlock()
			}
		}()
	}
	res, err := s.Stack.Sandbox.Run(r.Context(), user, job, started)
	mu.Lock()
	defer mu.Unlock()
	was := begun
	begun = false // no more spaces
	if r.Context().Err() != nil {
		return
	}
	conn.SetWriteDeadline(time.Now().Add(transfer))
	if err == nil {
		json.NewEncoder(w).Encode(res)
		return
	}
	var bad sandbox.BadRequest
	status, code, msg := http.StatusInternalServerError, "M_UNKNOWN", "Honeycomb couldn't run the code. Its log says why"
	switch {
	case errors.As(err, &bad):
		status, code, msg = http.StatusBadRequest, "M_INVALID_PARAM", bad.Error()
	case errors.Is(err, sandbox.ErrBusy):
		status, code, msg = http.StatusTooManyRequests, "M_LIMIT_EXCEEDED", err.Error()
	default:
		log.Printf("Sandbox: %v", err)
	}
	if was {
		json.NewEncoder(w).Encode(map[string]string{"errcode": code, "error": msg})
		return
	}
	clientErr(w, status, code, msg)
}

// siteDetails is what the activity log says of code that may reach sites. An
// entry holds 300 letters, and every site has to be in there.
func siteDetails(what string, sites []string) []string {
	about := []string{what}
	for i, site := range sites {
		switch last := len(about) - 1; {
		case i == 0:
			about[0] += ", with internet: " + site
		case len(about[last])+len(site) < 290:
			about[last] += " " + site
		default:
			about = append(about, "and "+site)
		}
	}
	return about
}

// searches is how many one person can make in a minute. Search engines turn
// away a server that asks too often, for everyone on it.
const searches = 30

type pace struct {
	mu   sync.Mutex
	made map[string][]time.Time
}

// allow says whether who may go ahead, and counts it if so.
func (p *pace) allow(who string, limit int, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.made == nil {
		p.made = map[string][]time.Time{}
	}
	recent := p.made[who][:0]
	for _, t := range p.made[who] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	ok := len(recent) < limit
	if ok {
		recent = append(recent, now)
	}
	p.made[who] = recent
	return ok
}

func (s *Server) search(w http.ResponseWriter, r *http.Request, user string) {
	if !s.Settings.Get().Tools.Search {
		clientErr(w, http.StatusNotFound, "M_UNRECOGNIZED", stack.ErrNoSearch.Error())
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	query := stack.SearchQuery{Text: strings.TrimSpace(q.Get("q")), Page: page, Since: q.Get("since"), News: q.Get("news") == "true"}
	if query.Text == "" || len(query.Text) > 1000 {
		clientErr(w, http.StatusBadRequest, "M_INVALID_PARAM", "say what to search for, in under 1000 characters")
		return
	}
	if !s.paced.allow(user, searches, time.Now()) {
		clientErr(w, http.StatusTooManyRequests, "M_LIMIT_EXCEEDED", "that's a lot of searches. Wait a minute")
		return
	}
	res, err := s.Stack.Search(r.Context(), query)
	if err != nil {
		clientErr(w, http.StatusBadGateway, "M_UNKNOWN", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- the admin's side ----------------------------------------------------------

func (s *Server) getTools(w http.ResponseWriter, r *http.Request) {
	t := s.Settings.Get().Tools
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": t.Sandbox, "internet": t.SandboxInternet, "search": t.Search, "searchUrl": t.SearchURL, "browser": t.Browser,
		"windows": t.SandboxWindows, "windowsState": s.Stack.Sandbox.WindowsNow(r.Context())})
}

func (s *Server) enableTool(on bool) http.HandlerFunc {
	word := "off"
	if on {
		word = "on"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		title, enable := "Turn the code sandbox "+word, s.Stack.EnableSandbox
		switch r.PathValue("tool") {
		case "sandbox":
		case "internet":
			title, enable = "Turn internet for the sandbox "+word, s.Stack.EnableSandboxInternet
		case "windows":
			title, enable = "Delete the Windows sandbox", s.Stack.EnableWindows
			if on {
				title = "Install the Windows sandbox"
			}
		case "browser":
			title, enable = "Turn the browser "+word, s.Stack.EnableBrowser
		case "search":
			title, enable = "Turn web search "+word, s.Stack.EnableSearch
			// With the admin's own SearXNG, if they say so.
			var own struct {
				URL *string `json:"url"`
			}
			if on && r.ContentLength != 0 {
				if err := readJSON(r, &own); err != nil {
					writeErr(w, http.StatusBadRequest, err)
					return
				}
			}
			if own.URL != nil {
				address, err := stack.SearchAddress(*own.URL)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err)
					return
				}
				enable = func(ctx context.Context, _ bool, log func(string, ...any)) error {
					return s.Stack.UseSearch(ctx, address, log)
				}
			}
		default:
			writeErr(w, http.StatusNotFound, errors.New("no such tool"))
			return
		}
		s.startJob(w, title, func(ctx context.Context, log func(string, ...any)) error { return enable(ctx, on, log) })
	}
}

func (s *Server) testTool(w http.ResponseWriter, r *http.Request) {
	switch r.PathValue("tool") {
	case "sandbox":
		writeJSON(w, http.StatusOK, s.Stack.TestSandbox(r.Context()))
	case "internet":
		writeJSON(w, http.StatusOK, s.Stack.TestSandboxInternet(r.Context()))
	case "windows":
		writeJSON(w, http.StatusOK, s.Stack.TestWindows(r.Context()))
	case "browser":
		writeJSON(w, http.StatusOK, s.Stack.TestBrowser(r.Context()))
	case "search":
		writeJSON(w, http.StatusOK, s.Stack.TestSearch(r.Context()))
	default:
		writeErr(w, http.StatusNotFound, errors.New("no such tool"))
	}
}
