package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func TestCheckProvider(t *testing.T) {
	algs := []string{"RS256"}
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                srv.URL + "/application/o/matrix/",
			"authorization_endpoint":                srv.URL + "/authorize",
			"token_endpoint":                        srv.URL + "/token",
			"jwks_uri":                              srv.URL + "/jwks",
			"scopes_supported":                      []string{"openid", "profile", "email"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
			"id_token_signing_alg_values_supported": algs,
		})
	}))
	defer srv.Close()
	old := discoveryClient
	discoveryClient = srv.Client()
	defer func() { discoveryClient = old }()

	issuer := srv.URL + "/application/o/matrix/"
	if res := checkProvider(context.Background(), issuer, "client_secret_basic"); !res.OK {
		t.Fatalf("good provider failed: %v", res.Errors)
	}
	res := checkProvider(context.Background(), strings.TrimSuffix(issuer, "/"), "client_secret_basic")
	if res.OK || !strings.Contains(strings.Join(res.Errors, " "), "doesn't exactly match") {
		t.Errorf("issuer mismatch not caught: %v", res.Errors)
	}
	algs = []string{"HS256"}
	res = checkProvider(context.Background(), issuer, "client_secret_basic")
	if res.OK || !strings.Contains(strings.Join(res.Errors, " "), "HS256") {
		t.Errorf("HS256-only provider not caught: %v", res.Errors)
	}
}

func TestAuthRequestKeepsSecret(t *testing.T) {
	id := settings.NewULID()
	cur := settings.Auth{Providers: []settings.Provider{{ID: id, ClientSecret: "stored"}}}
	req := authRequest{PublicURL: "https://auth.example.com", Providers: []providerRequest{{Provider: settings.Provider{ID: id, Name: "A"}}, {Provider: settings.Provider{Name: "B"}, ClientSecret: "new"}}}
	next := req.merge(cur)
	if next.PublicURL != "https://auth.example.com/" {
		t.Errorf("public URL = %q", next.PublicURL)
	}
	if next.Providers[0].ClientSecret != "stored" {
		t.Error("empty secret didn't keep the stored one")
	}
	if !settings.IsULID(next.Providers[1].ID) || next.Providers[1].ClientSecret != "new" || next.Providers[1].UsernameClaim != "preferred_username" {
		t.Errorf("new provider = %#v", next.Providers[1])
	}
}
