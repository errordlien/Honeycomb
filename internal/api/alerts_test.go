package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/errordlien/honeycomb/internal/alerts"
	"github.com/errordlien/honeycomb/internal/settings"
)

func TestBridgeLogins(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_matrix/provision/v3/whoami", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.URL.Query().Get("user_id") != "@me:example.com" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, `{"logins":[{"state_event":"BAD_CREDENTIALS","state_ts":1,"id":"614","name":"+614",
			"state":{"state_event":"BAD_CREDENTIALS","error":"wa-logged-out","message":"You were logged out","user_action":"RELOGIN"}}]}`)
	})
	mux.HandleFunc("GET /_matrix/provision/v1/ping", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"Discord":{"id":"42","logged_in":true,"connected":false}}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer func(old func(string) string) { bridgeAddress = old }(bridgeAddress)
	bridgeAddress = func(string) string { return srv.URL }

	for typeID, want := range map[string]alerts.Login{
		"whatsapp": {ID: "614", Name: "+614", State: "BAD_CREDENTIALS", Message: "You were logged out", UserAction: "RELOGIN"},
		"discord":  {ID: "42", Name: "Discord account 42", State: "TRANSIENT_DISCONNECT"},
	} {
		b := settings.Bridge{ID: typeID, Type: typeID}
		b.Secrets.Provisioning = "secret"
		got, err := BridgeLogins(context.Background(), b, "@me:example.com")
		if err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("%s: %+v %v", typeID, got, err)
		}
	}
	if _, err := BridgeLogins(context.Background(), settings.Bridge{ID: "whatsapp", Type: "whatsapp"}, "@me:example.com"); err == nil {
		t.Error("a refusal looks like having no logins")
	}
}
