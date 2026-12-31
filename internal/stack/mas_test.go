package stack

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

const phoneWarning = `

===== Warnings =====
These potential issues should be considered before migrating from Synapse to MAS right now:

• Synapse database contains 1 non-email 3PIDs (probably phone numbers), which will be migrated but are not supported by MAS.

`

const errorsHead = "\n===== Errors =====\nThese issues prevent migrating from Synapse to MAS right now:\n\n"

func TestReadSyn2mas(t *testing.T) {
	oldMAS := "• Synapse database has 2 mapping entries from a previously-configured MAS instance. If this is from a previous migration attempt, run the following SQL query\n\n"
	missing := "• Synapse config contains an OpenID Connect or OAuth2 provider 'oidc-authentik' (issuer: \"x\") used by 1 users which must also be configured in the MAS configuration as an upstream provider.\n\n"
	for name, c := range map[string]struct {
		code     int
		out      string
		err      string
		oldMAS   bool
		warnings int
	}{
		"clean":                        {0, "Check completed successfully", "", false, 0},
		"a phone number is a warning":  {11, phoneWarning, "", false, 1},
		"an earlier MAS is cleared":    {10, errorsHead + oldMAS + phoneWarning, "", true, 1},
		"errors aren't hidden":         {10, errorsHead + oldMAS + missing + phoneWarning, "oidc-authentik", true, 1},
		"no replacement for SAML":      {11, strings.Replace(phoneWarning, "• ", "• Synapse config contains SAML2 auth configuration which will need to be manually mapped as x.\n• ", 1), "SAML2", false, 1},
		"a crash isn't a warning":      {1, "Error: could not connect", "could not connect", false, 0},
		"unknown errors aren't passed": {10, "something new", "something new", false, 0},
	} {
		v, err := readSyn2mas(c.code, c.out)
		if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: err = %v", name, err)
		}
		if v.oldMAS != c.oldMAS || len(v.warnings) != c.warnings {
			t.Errorf("%s: %+v", name, v)
		}
	}
}

func TestImportedProvidersOnSignInPage(t *testing.T) {
	dir := t.TempDir()
	st, err := settings.Open(filepath.Join(dir, "honeycomb.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(inspectOnly{}, st, Paths{Local: dir, Host: "/host"})
	if _, err := st.Update(func(s *settings.Settings) error { s.ServerName = "old.test"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := m.writeOverrides("synapse", yamlx.Overrides{Set: map[string]any{
		"matrix_authentication_service": map[string]any{"enabled": false},
		"oidc_providers":                []any{map[string]any{"idp_id": "authentik", "issuer": "https://sso.test/", "client_id": "a", "client_secret": "s"}},
	}}); err != nil {
		t.Fatal(err)
	}
	form, added := m.SignInForm()
	if len(form.Providers) != 1 || form.Providers[0].ClientSecret != "s" || len(added) != 1 {
		t.Fatalf("%+v %v", form.Providers, added)
	}
	s := st.Get()
	if tree, _ := m.synapseTree(s); tree["matrix_authentication_service"] != nil || tree["oidc_providers"] == nil {
		t.Errorf("before MAS: %v", tree)
	}
	// Saved once, it isn't offered again.
	if _, err := st.Update(func(s *settings.Settings) error { s.Auth.Providers = form.Providers; return nil }); err != nil {
		t.Fatal(err)
	}
	if form, added := m.SignInForm(); len(form.Providers) != 1 || len(added) != 0 {
		t.Errorf("offered twice: %+v", form.Providers)
	}
	// Under MAS, Synapse can't have either of them.
	s.Auth.Enabled = true
	s.Auth.Secrets.MatrixSecret = "m"
	tree, err := m.synapseTree(s)
	if err != nil {
		t.Fatal(err)
	}
	if mas, _ := tree["matrix_authentication_service"].(map[string]any); mas["enabled"] != true || tree["oidc_providers"] != nil {
		t.Errorf("under MAS: %v", tree)
	}
}
