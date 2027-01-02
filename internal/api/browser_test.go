package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/browser"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
)

// hereBox is a Docker whose containers and networks are all this computer.
type hereBox struct{ slowBox }

func (hereBox) Inspect(_ context.Context, id string) (*docker.ContainerInfo, error) {
	info := &docker.ContainerInfo{ID: id}
	info.State.Running = true
	info.NetworkSettings.Networks = map[string]struct{ IPAddress string }{}
	for _, user := range []string{"@a:x", "@b:x"} {
		info.NetworkSettings.Networks[browser.NetworkOf(user)] = struct{ IPAddress string }{"127.0.0.1"}
	}
	return info, nil
}
func (hereBox) Stop(context.Context, string, time.Duration) error                    { return nil }
func (hereBox) CreateClosedNetwork(context.Context, string, map[string]string) error { return nil }
func (hereBox) ConnectNetwork(context.Context, string, string, ...string) error      { return nil }
func (hereBox) DisconnectNetwork(context.Context, string, string) error              { return nil }
func (hereBox) RemoveNetwork(context.Context, string) error                          { return nil }
func (hereBox) Networks(context.Context, string) ([]string, error)                   { return nil, nil }

func TestBrowserLine(t *testing.T) {
	usual := beat
	beat = 20 * time.Millisecond
	defer func() { beat = usual }()
	// A browser that repeats what it's told, with a line break in it.
	door, err := net.Listen("tcp", "127.0.0.1:9222")
	if err != nil {
		t.Skip("something else uses the browser's port:", err)
	}
	gone := make(chan struct{})
	go http.Serve(door, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json/version" {
			io.WriteString(w, `{"webSocketDebuggerUrl":"ws://elsewhere.example/devtools/browser/x"}`)
			return
		}
		line, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for {
			_, data, err := line.Read(context.Background())
			if err != nil {
				close(gone)
				return
			}
			line.Write(context.Background(), websocket.MessageText, []byte("{\"said\":\n"+string(data)+"}"))
		}
	}))
	defer door.Close()

	s := clientServer(t)
	s.Audit = audit.New(t.TempDir() + "/audit.jsonl")
	s.Stack = &stack.Manager{Browser: browser.New(hereBox{}, func() string { return "me" }, t.TempDir())}
	mux := http.NewServeMux()
	as := func(fn func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { fn(w, r, r.Header.Get("X-User")) }
	}
	mux.HandleFunc("POST /browser", as(s.openBrowser))
	mux.HandleFunc("POST /search/browser", as(s.openSearch))
	mux.HandleFunc("POST /browser/{line}", as(s.tellBrowser))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ask := func(user, path, body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-User", user)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := ask("@a:x", "/browser", ""); resp.StatusCode != 404 {
		t.Error("opened while it's off:", resp.StatusCode)
	}
	if resp := ask("@a:x", "/search/browser", ""); resp.StatusCode != 404 {
		t.Error("searched while it's off:", resp.StatusCode)
	}
	s.Settings.Update(func(st *settings.Settings) error { st.Tools.Browser = true; return nil })
	if resp := ask("@a:x", "/browser", ""); resp.StatusCode != 503 {
		t.Error("opened before its image was there:", resp.StatusCode)
	}
	s.Settings.Update(func(st *settings.Settings) error { st.Tools.BrowserImage = browser.Image(); return nil })

	resp := ask("@a:x", "/browser", "")
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	lines, beats := bufio.NewScanner(resp.Body), 0
	next := func() string {
		for lines.Scan() {
			if lines.Text() != "" {
				return lines.Text()
			}
			beats++
		}
		t.Fatal("the line ended:", lines.Err())
		return ""
	}
	var first struct{ Line string }
	if json.Unmarshal([]byte(next()), &first); len(first.Line) < 20 {
		t.Fatal("no name for the line")
	}
	if resp := ask("@b:x", "/browser/"+first.Line, `{"id":1}`); resp.StatusCode != 404 {
		t.Error("someone else could use the line:", resp.StatusCode)
	}
	if resp := ask("@a:x", "/browser/"+first.Line, "{\"id\":1}\n\n{\"id\":2}\n"); resp.StatusCode != 200 {
		t.Error(resp.StatusCode)
	}
	if got := next() + next(); got != `{"said":{"id":1}}{"said":{"id":2}}` {
		t.Error(got)
	}
	time.Sleep(100 * time.Millisecond)
	ask("@a:x", "/browser/"+first.Line, `{"id":3}`)
	if next(); beats == 0 {
		t.Error("nothing said that it's still there")
	}
	resp.Body.Close()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("the browser still has a line that the app closed")
	}
	if resp := ask("@a:x", "/browser/"+first.Line, `{"id":4}`); resp.StatusCode != 404 {
		t.Error("a closed line still takes messages:", resp.StatusCode)
	}
}
