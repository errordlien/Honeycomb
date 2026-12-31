package render

import (
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

func synapseTree(t *testing.T, y string) map[string]any {
	t.Helper()
	tree, err := yamlx.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

const authentikInSynapse = `
server_name: tuparker.com
enable_3pid_changes: true
password_config: {enabled: true, pepper: salt}
oidc_providers:
  - idp_id: authentik
    idp_name: Authentik
    issuer: https://sso.tuparker.com/application/o/matrix/
    client_id: abc
    client_secret: shh
    scopes: [openid, profile, email]
    allow_existing_users: true
    user_mapping_provider:
      config: {localpart_template: "{{ user.nickname }}", display_name_template: "{{ user.name }}"}
`

func TestSynapseProviders(t *testing.T) {
	tree := synapseTree(t, authentikInSynapse)
	got := SynapseProviders(tree, "tuparker.com")
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	p := got[0]
	if p.SynapseIdpID != "oidc-authentik" || p.Name != "Authentik" || p.ClientSecret != "shh" || p.UsernameClaim != "nickname" ||
		!p.LinkExisting || p.AuthMethod != "client_secret_basic" || p.Scope != "openid profile email" || len(p.Notes) != 0 {
		t.Errorf("%+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Error(err)
	}
	// The ID is part of the redirect address people paste into Authentik.
	if again := SynapseProviders(tree, "tuparker.com"); again[0].ID != p.ID {
		t.Error("the ID changed between reads")
	}

	odd := SynapseProviders(synapseTree(t, `
oidc_config: {enabled: false, issuer: "https://a.test/", client_id: a}
oidc_providers:
  - issuer: https://b.test/
    client_id: b
    client_secret_path: /data/secret
    user_mapping_provider: {config: {subject_claim: email, localpart_template: "{{ user.email.split('@')[0] }}"}}
`), "x")
	if len(odd) != 1 || odd[0].SynapseIdpID != "oidc" || len(odd[0].Notes) != 3 || odd[0].UsernameClaim != "preferred_username" {
		t.Errorf("%+v", odd)
	}
}

func TestMatchSynapseProviders(t *testing.T) {
	syn := SynapseProviders(synapseTree(t, authentikInSynapse), "tuparker.com")
	ps := []settings.Provider{{Name: "Other", Issuer: "https://other.test/"}, {Name: "By hand", Issuer: "https://sso.tuparker.com/application/o/matrix"}}
	if got := MatchSynapseProviders(ps, syn); len(got) != 1 || ps[1].SynapseIdpID != "oidc-authentik" || ps[0].SynapseIdpID != "" {
		t.Errorf("%v %+v", got, ps)
	}
}

func TestSyn2masConfig(t *testing.T) {
	live := synapseTree(t, authentikInSynapse)
	out := Syn2masConfig(live, []settings.Provider{{SynapseIdpID: "oidc-authentik"}, {SynapseIdpID: "oidc-old", Issuer: "https://old.test/", ClientID: "o"}, {}})
	if _, ok := out["enable_3pid_changes"]; ok {
		t.Error("enable_3pid_changes would stop syn2mas")
	}
	if _, ok := out["password_config"]; !ok {
		t.Error("syn2mas needs the pepper")
	}
	l := out["oidc_providers"].([]any)
	if len(l) != 2 || l[1].(map[string]any)["idp_id"] != "old" {
		t.Errorf("%v", l)
	}
	if len(live["oidc_providers"].([]any)) != 1 || live["enable_3pid_changes"] != true {
		t.Error("changed the live config")
	}
}

func TestStripForMAS(t *testing.T) {
	tree := synapseTree(t, authentikInSynapse)
	if got := strings.Join(StripForMAS(tree), " "); got != "enable_3pid_changes oidc_providers password_config" {
		t.Error(got)
	}
	if len(tree) != 1 {
		t.Errorf("%v", tree)
	}
}
