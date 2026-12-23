package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/bridges"
	"github.com/errordlien/honeycomb/internal/settings"
)

func TestOldLogins(t *testing.T) {
	loggedIn := ""
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, code int, body string) { w.WriteHeader(code); io.WriteString(w, body) }
	mux.HandleFunc("GET /_matrix/provision/v1/ping", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.URL.Query().Get("user_id") != "@me:example.com" {
			reply(w, 401, `{"error":"no"}`)
			return
		}
		if loggedIn == "" {
			reply(w, 200, `{"Discord":{"logged_in":false}}`)
			return
		}
		reply(w, 200, `{"Discord":{"id":"42","logged_in":true,"connected":true}}`)
	})
	mux.HandleFunc("POST /_matrix/provision/v1/login/token", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Token string }
		json.NewDecoder(r.Body).Decode(&b)
		if b.Token != "Bot good" {
			reply(w, 401, `{"success":false,"error":"Failed to connect to Discord"}`)
			return
		}
		loggedIn = b.Token
		reply(w, 200, `{"success":true,"id":"42"}`)
	})
	mux.HandleFunc("GET /_matrix/provision/v1/whoami", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, `{"googlechat":null}`)
	})
	mux.HandleFunc("POST /_matrix/provision/v1/login", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), `"compass":"c"`) {
			t.Errorf("cookies: %s", b)
		}
		reply(w, 200, `{"status":"fail","error":"expired"}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer func(old func(string) string) { bridgeAddress = old }(bridgeAddress)
	bridgeAddress = func(string) string { return srv.URL }

	do := func(typeID, method, path, body string) (int, string) {
		if !provisionAllowed(method, path) {
			t.Errorf("%s %s isn't a login route", method, path)
		}
		ty, _ := bridges.Lookup(typeID)
		b := settings.Bridge{ID: typeID, Type: typeID}
		b.Secrets.Provisioning = "secret"
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		r.SetPathValue("path", path)
		w := httptest.NewRecorder()
		(&Server{}).oldProvision(w, r, b, ty, "@me:example.com")
		return w.Code, w.Body.String()
	}
	check := func(typeID, method, path, body string, code int, want string) {
		t.Helper()
		if c, got := do(typeID, method, path, body); c != code || !strings.Contains(got, want) {
			t.Errorf("%s %s: %d %s", method, path, c, got)
		}
	}
	check("discord", "GET", "v3/whoami", "", 200, `"logins":[]`)
	check("discord", "GET", "v3/login/flows", "", 200, `"id":"bot"`)
	check("discord", "POST", "v3/login/start/token", "{}", 200, `"type":"cookies"`)
	check("discord", "POST", "v3/login/start/bot", "{}", 200, `"type":"user_input"`)
	check("discord", "POST", "v3/login/start/nope", "{}", 404, "no such way")
	check("discord", "POST", "v3/login/step/bot/bot/cookies", `{"token":"good"}`, 400, "isn't this login's step")
	check("discord", "POST", "v3/login/step/bot/bot/user_input", `{}`, 400, "token is missing")
	check("discord", "POST", "v3/login/step/bot/bot/user_input", `{"token":"bad"}`, 502, "Failed to connect to Discord")
	check("discord", "POST", "v3/login/step/bot/bot/user_input", `{"token":" good "}`, 200, `"type":"complete"`)
	check("discord", "GET", "v3/whoami", "", 200, `"state_event":"CONNECTED"`)
	check("discord", "GET", "v3/logins", "", 200, `"42"`)
	check("googlechat", "GET", "v3/whoami", "", 200, `"logins":[]`)
	check("googlechat", "POST", "v3/login/step/cookies/cookies/cookies", `{"compass":"c","ssid":"1","sid":"2","osid":"3","hsid":"4"}`, 502, "expired")
	check("googlechat", "POST", "v3/login/cancel/cookies", "{}", 200, "{}")
}
