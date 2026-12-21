package render

import (
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

func masSettings(t *testing.T) settings.Settings {
	s := *settings.Defaults()
	s.ServerName, s.PublicBaseURL = "tuparker.com", "https://matrix.tuparker.com/"
	s.Registration = settings.Registration{Open: true, RequireToken: true}
	s.Auth.Enabled, s.Auth.PublicURL = true, "https://auth.tuparker.com/"
	sec, err := settings.NewMASSecrets()
	if err != nil {
		t.Fatal(err)
	}
	s.Auth.Secrets = sec
	return s
}

func TestSynapseHandsLoginToMAS(t *testing.T) {
	s := masSettings(t)
	cfg := SynapseBase(s)
	mas, ok := cfg["matrix_authentication_service"].(map[string]any)
	if !ok || mas["secret"] != s.Auth.Secrets.MatrixSecret || mas["endpoint"] != "http://honeycomb-mas:8080/" {
		t.Fatalf("matrix_authentication_service = %#v", cfg["matrix_authentication_service"])
	}
	for _, k := range []string{"enable_registration", "registration_requires_token", "enable_registration_without_verification"} {
		if _, ok := cfg[k]; ok {
			t.Errorf("%s is still set; MAS owns sign-up", k)
		}
	}
	s.Auth.Enabled = false
	if _, ok := SynapseBase(s)["matrix_authentication_service"]; ok {
		t.Error("MAS section present while MAS is off")
	}
}

func TestMASBase(t *testing.T) {
	s := masSettings(t)
	s.Auth.HoneycombURL = "https://honeycomb.tuparker.com"
	s.Auth.Providers = []settings.Provider{{
		ID: settings.NewULID(), Enabled: true, Name: "Authentik", Issuer: "https://sso.tuparker.com/application/o/matrix/",
		ClientID: "id", ClientSecret: "secret", AuthMethod: "client_secret_basic", Scope: "openid profile email",
		UsernameClaim: "preferred_username", LinkExisting: true, SynapseIdpID: "oidc-authentik",
	}}
	cfg := MASBase(s)
	check := func(path string, want any) {
		t.Helper()
		got, _ := yamlx.Get(cfg, path)
		if !yamlx.Equal(got, want) {
			t.Errorf("%s = %#v, want %#v", path, got, want)
		}
	}
	check("matrix.homeserver", "tuparker.com")
	check("matrix.secret", s.Auth.Secrets.MatrixSecret)
	check("http.public_base", "https://auth.tuparker.com/")
	check("account.password_registration_enabled", true)
	check("account.password_registration_token_required", true)
	providers, _ := yamlx.Get(cfg, "upstream_oauth2.providers")
	p := providers.([]any)[0].(map[string]any)
	if p["client_secret"] != "secret" || p["synapse_idp_id"] != "oidc-authentik" {
		t.Errorf("provider = %#v", p)
	}
	lp := p["claims_imports"].(map[string]any)["localpart"].(map[string]any)
	if lp["template"] != "{{ user.preferred_username }}" || lp["on_conflict"] != "add" {
		t.Errorf("localpart import = %#v", lp)
	}
	clients, _ := yamlx.Get(cfg, "clients")
	c := clients.([]any)[0].(map[string]any)
	uris := c["redirect_uris"].([]any)
	if uris[0] != "https://honeycomb.tuparker.com/api/auth/callback" {
		t.Errorf("redirect = %v", uris)
	}
	out, _ := yamlx.Marshal(cfg)
	if !strings.Contains(string(out), "BEGIN RSA PRIVATE KEY") || !strings.Contains(string(out), "BEGIN EC PRIVATE KEY") {
		t.Error("signing keys missing")
	}

	s.Auth.Passwords = false
	cfg = MASBase(s)
	check("passwords.enabled", false)
	check("account.password_registration_enabled", false)
}
