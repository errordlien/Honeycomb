package stack

import (
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

func guarded(t *testing.T, edit func(map[string]any)) CheckResult {
	t.Helper()
	s := *settings.Defaults()
	s.ServerName, s.PublicBaseURL = "tuparker.com", "https://matrix.tuparker.com/"
	tree := yamlx.Clone(render.SynapseBase(s)).(map[string]any)
	edit(tree)
	var res CheckResult
	guardSynapse(s, tree, &res)
	return res
}

func TestGuardAllowsGeneratedConfig(t *testing.T) {
	if res := guarded(t, func(map[string]any) {}); len(res.Errors)+len(res.Warnings) > 0 {
		t.Fatalf("generated config tripped the guards: %+v", res)
	}
}

func TestGuardBlocksDangerousEdits(t *testing.T) {
	cases := map[string]func(map[string]any){
		"server_name":      func(m map[string]any) { m["server_name"] = "other.com" },
		"signing_key_path": func(m map[string]any) { m["signing_key_path"] = "/tmp/key" },
		"database":         func(m map[string]any) { delete(m, "database") },
		"listener":         func(m map[string]any) { m["listeners"] = []any{map[string]any{"port": 9000}} },
	}
	for want, edit := range cases {
		res := guarded(t, edit)
		if len(res.Errors) == 0 || !strings.Contains(strings.Join(res.Errors, " "), strings.Split(want, "_")[0]) {
			t.Errorf("%s: expected a blocking error, got %+v", want, res)
		}
	}
}

func TestGuardWarnsOnOpenRegistration(t *testing.T) {
	res := guarded(t, func(m map[string]any) {
		m["enable_registration"] = true
		m["registration_requires_token"] = false
	})
	if len(res.Errors) != 0 || len(res.Warnings) != 1 {
		t.Fatalf("expected one warning, got %+v", res)
	}
}
