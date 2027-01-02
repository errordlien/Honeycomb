package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/sandbox"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
)

// spaceBox is a Docker whose only container is a program on this computer.
type spaceBox struct {
	slowBox
	t *testing.T
}

type talk struct {
	io.Reader
	io.WriteCloser
}

func (b spaceBox) Attach(ctx context.Context, _ string) (io.ReadWriteCloser, error) {
	c := exec.CommandContext(ctx, "python3", "-I", "../sandbox/image/workspace.py")
	c.Env = append(c.Environ(), "WORKSPACE="+b.t.TempDir(), "WORKSPACE_PROXY=0")
	in, _ := c.StdinPipe()
	out, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		return nil, err
	}
	b.t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	return talk{out, in}, nil
}

func TestWorkspaceOverHTTP(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("there's no Python here")
	}
	s := clientServer(t)
	s.Audit = audit.New(t.TempDir() + "/audit.jsonl")
	s.Stack = &stack.Manager{Sandbox: sandbox.New(spaceBox{t: t}, t.TempDir(), "")}
	mux := http.NewServeMux()
	for pattern, fn := range map[string]func(http.ResponseWriter, *http.Request, string){
		"POST /w/{session}": s.openWorkspace, "DELETE /w/{session}": s.stopWorkspace, "POST /w/{session}/run": s.runInWorkspace,
		"PUT /w/{session}/file": s.putInWorkspace, "GET /w/{session}/file": s.getFromWorkspace,
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { fn(w, r, "@a:x") })
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ask := func(method, path, body string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(method, srv.URL+"/w/abcdefghijklmnop"+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}
	if code, _ := ask("POST", "", ""); code != 404 {
		t.Error("it started while that's off:", code)
	}
	s.Settings.Update(func(st *settings.Settings) error { st.Tools.Sandbox = true; return nil })
	if code, _ := ask("POST", "/run", `{"command":"true"}`); code != 404 {
		t.Error("ran in one that isn't there:", code)
	}
	if _, _, err := s.Stack.Sandbox.Open(t.Context(), "@a:x", "abcdefghijklmnop"); err != nil {
		t.Fatal(err)
	}
	if code, body := ask("PUT", "/file?path=a/b.txt", "hé"); code != 200 {
		t.Error(code, body)
	}
	if code, body := ask("GET", "/file?path=a/b.txt", ""); code != 200 || body != "hé" {
		t.Error(code, body)
	}
	if code, body := ask("GET", "/file?path=a/c.txt", ""); code != 400 || !strings.Contains(body, "no such file") {
		t.Error(code, body)
	}
	code, body := ask("POST", "/run", `{"command":"cat b.txt; exit 2","folder":"a"}`)
	if code != 200 || !strings.Contains(body, `{"text":"hé"}`) || !strings.Contains(body, `"exit":2`) || !strings.Contains(body, `"folder":"a"`) {
		t.Error(code, body)
	}
	if _, body := ask("POST", "/run", `{"command":"true","folder":"nowhere"}`); !strings.Contains(body, "isn't there any more") {
		t.Error(body)
	}
	if code, _ := ask("POST", "/run", `{"command":"true","sites":["pypi.org"]}`); code != 403 {
		t.Error("used the internet while that's off:", code)
	}
	if code, _ := ask("DELETE", "", ""); code != 200 {
		t.Error(code)
	}
	if code, _ := ask("GET", "/file?path=a/b.txt", ""); code != 404 {
		t.Error("it's still there:", code)
	}
}

func TestSaidKeepsLettersWhole(t *testing.T) {
	var got bytes.Buffer
	o := &said{line: func(v any) error { got.WriteString(v.(map[string]string)["text"]); return nil }}
	for _, b := range []byte("a€😀b") {
		o.Write([]byte{b})
	}
	if got.String() != "a€😀b" {
		t.Errorf("%q", got.String())
	}
}
