package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/auth"
	"github.com/errordlien/honeycomb/internal/jobs"
	"github.com/errordlien/honeycomb/internal/settings"
)

func TestAudit(t *testing.T) {
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "audit.jsonl")
	s := &Server{Settings: store, Auth: auth.New(store, dir), Jobs: jobs.NewRunner(), Audit: audit.New(path), UI: fstest.MapFS{}}
	s.Jobs.Done = AuditJob(s.Audit)
	const password = "a long test password"
	if err := s.Auth.SetPassword(password); err != nil {
		t.Fatal(err)
	}
	entries := func() []audit.Entry {
		data, _ := os.ReadFile(path)
		if bytes.Contains(data, []byte(password)) || bytes.Contains(data, []byte("hunter2")) || bytes.Contains(data, []byte("61400000000")) {
			t.Fatalf("a secret is in the log: %s", data)
		}
		var out []audit.Entry
		for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var e audit.Entry
			if json.Unmarshal([]byte(l), &e) == nil {
				out = append(out, e)
			}
		}
		return out
	}
	var cookies []*http.Cookie
	do := func(method, path, body string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "192.168.1.9:5"
		r.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if got := w.Result().Cookies(); len(got) > 0 {
			cookies = got
		}
		return w.Code
	}
	last := func(want audit.Entry) {
		t.Helper()
		all := entries()
		if len(all) == 0 {
			t.Fatal("nothing recorded")
		}
		got := all[len(all)-1]
		if got.Time.IsZero() {
			t.Error("no time")
		}
		got.Time, got.Job = time.Time{}, ""
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
	const from = "192.168.1.9"

	do("POST", "/api/login", `{"password":"hunter2"}`)
	last(audit.Entry{From: from, Action: "sign in", Detail: "admin password", Result: audit.Refused})
	do("POST", "/api/login", `{"password":"`+password+`"}`)
	last(audit.Entry{Who: "admin", From: from, Action: "sign in", Detail: "admin password", Result: audit.OK})
	n := len(entries())

	// Reading isn't recorded, nor is anything from a stranger.
	do("GET", "/api/settings", "")
	saved := cookies
	cookies = nil
	if do("POST", "/api/backups/run", "{}") != http.StatusUnauthorized {
		t.Error("let in")
	}
	cookies = saved
	if len(entries()) != n {
		t.Errorf("recorded: %+v", entries()[n:])
	}

	if code := do("PUT", "/api/backups/settings", `{"newPassword":"hunter2"}`); code != http.StatusBadRequest {
		t.Errorf("a short password: %d", code)
	}
	last(audit.Entry{Who: "admin", From: from, Action: "PUT /api/backups/settings", Result: audit.Failed})
	do("POST", "/api/bridges/whatsapp/provision/v3/logout/61400000000", "{}")
	last(audit.Entry{Who: "admin", From: from, Action: "POST /api/bridges/{id}/provision/{path...}", On: "whatsapp", Detail: "v3/logout", Result: audit.Failed})

	// A job has an entry when it starts and one when it ends.
	h := s.authed(func(w http.ResponseWriter, r *http.Request) {
		s.startJob(w, "Test job", func(context.Context, func(string, ...any)) error { return errors.New("hunter2") })
	})
	r := httptest.NewRequest("POST", "/", nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	h.ServeHTTP(httptest.NewRecorder(), r)
	var started, ended audit.Entry
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && (started.Job == "" || ended.Job == ""); time.Sleep(5 * time.Millisecond) {
		for _, e := range entries() {
			if e.Result == audit.Started {
				started = e
			} else if e.Action == "job finished" {
				ended = e
			}
		}
	}
	if started.Job == "" || started.Job != ended.Job || ended.Result != audit.Failed || ended.Detail != "Test job" {
		t.Errorf("started %+v, ended %+v", started, ended)
	}

	// Locked out, strangers can't fill the file.
	cookies = nil
	for range 15 {
		do("POST", "/api/login", `{"password":"hunter2"}`)
	}
	refused := 0
	for _, e := range entries() {
		if e.Result == audit.Refused {
			refused++
		}
	}
	if refused != 10 {
		t.Errorf("%d refused sign-ins recorded", refused)
	}
}
