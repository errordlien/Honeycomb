package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
)

func TestSwarmsOwnCalls(t *testing.T) {
	s := clientServer(t)
	s.Stack = stack.New(nil, s.Settings, stack.Paths{Local: t.TempDir()})
	s.Settings.Update(func(st *settings.Settings) error {
		st.ServerName, st.Swarm.Enabled, st.Swarm.Secrets = "x.org", true, settings.NewSwarmSecrets()
		return nil
	})
	admin := "Bearer " + s.Settings.Get().Swarm.Secrets.Admin
	ask := func(h http.Handler, method, body, auth, user string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		r.Header.Set("Authorization", auth)
		if user != "" {
			r.Header.Set("X-Honeycomb-User", user)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	keys := http.HandlerFunc(s.swarmKeys)
	for _, auth := range []string{"", "Bearer ", "Bearer x", admin + "x"} {
		if w := ask(keys, "GET", "", auth, ""); w.Code != 403 {
			t.Error("keys for", auth, w.Code)
		}
	}
	if w := ask(keys, "GET", "", admin, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"ready":false`) {
		t.Error(w.Code, w.Body)
	}
	if w := ask(keys, "PUT", `{"keys":{"@a:x.org":"x"}}`, admin, ""); w.Code != 400 {
		t.Error("took a name for a key", w.Code)
	}

	var for_ string
	tools := s.forTools(func(_ http.ResponseWriter, _ *http.Request, user string) { for_ = user })
	if ask(tools, "GET", "", admin, "@a:x.org"); for_ != "@a:x.org" {
		t.Error("Swarm can't use tools for someone")
	}
	for_ = ""
	for _, c := range [][2]string{{"Bearer x", "@a:x.org"}, {"", "@a:x.org"}, {admin, "@a:evil.org"}, {admin, "a:x.org"}} {
		if w := ask(tools, "GET", "", c[0], c[1]); w.Code != 403 || for_ != "" {
			t.Error(c, w.Code, for_)
		}
	}
	// Its token is no use without saying for whom.
	if w := ask(tools, "GET", "", admin, ""); w.Code == 200 || for_ != "" {
		t.Error("no name", w.Code)
	}

	s.Settings.Update(func(st *settings.Settings) error { st.Swarm.Enabled = false; return nil })
	if w := ask(keys, "GET", "", admin, ""); w.Code != 403 {
		t.Error("answers while it's off", w.Code)
	}
	w := httptest.NewRecorder()
	s.linkSwarm(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"id":"x"}`)), "@a:x.org")
	if w.Code != 404 || !strings.Contains(w.Body.String(), "M_UNRECOGNIZED") {
		t.Error(w.Code, w.Body)
	}
}
