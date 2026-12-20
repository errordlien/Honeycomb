package yamlx

import (
	"reflect"
	"testing"
)

func TestDiffApplyRoundTrip(t *testing.T) {
	base, _ := Parse([]byte(`
server_name: example.com
listeners:
  - port: 8008
database:
  name: psycopg2
  args:
    host: db
    cp_min: 5
report_stats: false
url_preview_enabled: true
`))
	edited, _ := Parse([]byte(`
server_name: example.com
listeners:
  - port: 8008
  - port: 9000
database:
  name: psycopg2
  args:
    host: db
    cp_min: 10
report_stats: false
max_upload_size: 100M
`))
	o := Diff(base, edited)
	if !reflect.DeepEqual(o.Unset, []string{"url_preview_enabled"}) {
		t.Fatalf("unset = %v", o.Unset)
	}
	wantPaths := []string{"database.args.cp_min", "listeners", "max_upload_size", "url_preview_enabled (removed)"}
	if got := o.Paths(); !reflect.DeepEqual(got, wantPaths) {
		t.Fatalf("paths = %v", got)
	}
	if got := o.Apply(base); !Equal(got, edited) {
		t.Fatalf("apply mismatch:\n%v\n%v", got, edited)
	}
}

func TestOverridesSurviveBaseChange(t *testing.T) {
	o := Overrides{Set: map[string]any{"database": map[string]any{"args": map[string]any{"cp_max": 20}}}}
	newBase := map[string]any{"database": map[string]any{"args": map[string]any{"host": "db2", "cp_max": 10}}}
	got := o.Apply(newBase)
	args := got["database"].(map[string]any)["args"].(map[string]any)
	if args["host"] != "db2" || args["cp_max"] != 20 {
		t.Fatalf("got %v", args)
	}
	if newBase["database"].(map[string]any)["args"].(map[string]any)["cp_max"] != 10 {
		t.Fatal("base was modified")
	}
}

func TestEscapedPaths(t *testing.T) {
	base := map[string]any{"loggers": map[string]any{"synapse.storage": map[string]any{"level": "INFO"}, "keep": 1}}
	edited := map[string]any{"loggers": map[string]any{"keep": 1}}
	o := Diff(base, edited)
	if len(o.Unset) != 1 || o.Unset[0] != `loggers.synapse\.storage` {
		t.Fatalf("unset = %v", o.Unset)
	}
	if got := o.Apply(base); !Equal(got, edited) {
		t.Fatalf("got %v", got)
	}
}

func TestParseRejectsNonMapping(t *testing.T) {
	if _, err := Parse([]byte("- a\n- b\n")); err == nil {
		t.Fatal("expected error")
	}
	if m, err := Parse([]byte("")); err != nil || len(m) != 0 {
		t.Fatalf("empty doc: %v %v", m, err)
	}
}
