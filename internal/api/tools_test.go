package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/sandbox"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
)

// slowBox is a Docker whose containers take a moment.
type slowBox struct {
	reply          string
	sandbox.Docker // for what these tests don't get to
}

func (slowBox) Create(context.Context, docker.ContainerSpec) (string, error) { return "id", nil }
func (slowBox) Start(context.Context, string) error                          { return nil }
func (slowBox) Remove(context.Context, string) error                         { return nil }
func (slowBox) List(context.Context) ([]docker.ContainerSummary, error)      { return nil, nil }
func (slowBox) Wait(context.Context, string) (int, error)                    { return 0, nil }
func (b slowBox) Converse(context.Context, string, []byte, int64) (func() ([]byte, error), error) {
	return func() ([]byte, error) {
		time.Sleep(100 * time.Millisecond)
		if b.reply == "" {
			return nil, errors.New("gone")
		}
		return []byte(b.reply), nil
	}, nil
}

func TestRunCode(t *testing.T) {
	usual := beat
	beat = 10 * time.Millisecond
	defer func() { beat = usual }()
	s := clientServer(t)
	trail := t.TempDir() + "/audit.jsonl"
	s.Audit = audit.New(trail)
	box := &slowBox{reply: `{"exitCode":0,"output":"42\n"}`}
	s.Stack = &stack.Manager{Sandbox: sandbox.New(box, t.TempDir(), "")}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.runCode(w, r, "@a:x") }))
	defer srv.Close()
	post := func(body string) (int, string) {
		t.Helper()
		resp, err := http.Post(srv.URL, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(out)
	}
	const good = `{"language":"python","code":"6*7"}`

	if code, _ := post(good); code != 404 {
		t.Error("ran while off:", code)
	}
	s.Settings.Update(func(st *settings.Settings) error { st.Tools.Sandbox = true; return nil })
	if code, body := post(good); code != 200 || !strings.Contains(body, "   ") || !strings.Contains(body, `"output":"42\n"`) {
		t.Error(code, body)
	}
	if code, body := post(`{"language":"cobol","code":"x"}`); code != 400 || !strings.Contains(body, "M_INVALID_PARAM") {
		t.Error(code, body)
	}
	if code, body := post(`{"language":"bash","code":"x","sites":["pypi.org"]}`); code != 403 || !strings.Contains(body, "AI tools") {
		t.Error("used the internet while that's off:", code, body)
	}
	if code, _ := post("nonsense"); code != 400 {
		t.Error(code)
	}
	box.reply = ""
	if code, body := post(good); code != 200 || !strings.Contains(body, `"errcode":"M_UNKNOWN"`) || strings.Contains(body, "gone") {
		t.Error("a run that failed on the way:", code, body)
	}
	if log, err := os.ReadFile(trail); err != nil || strings.Contains(string(log), "6*7") {
		t.Error("the code is in the activity log")
	}
}

func TestToolsNeedAToken(t *testing.T) {
	s := clientServer(t)
	mux := http.NewServeMux()
	s.clientRoutes(mux)
	for _, c := range [][2]string{{"POST", "/sandbox/run"}, {"GET", "/search?q=x"}, {"POST", "/browser"}, {"POST", "/browser/x"}, {"DELETE", "/browser"}} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(c[0], clientPrefix+c[1], nil))
		if w.Code != 401 {
			t.Error(c, w.Code)
		}
	}
}

func TestPace(t *testing.T) {
	var p pace
	now := time.Now()
	for i, want := range []bool{true, true, false} {
		if p.allow("a", 2, now) != want {
			t.Error("search", i+1, "in a minute")
		}
	}
	if !p.allow("b", 2, now) {
		t.Error("held back for someone else's searches")
	}
	if !p.allow("a", 2, now.Add(time.Minute)) {
		t.Error("still held back a minute later")
	}
}
