package audit

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	var none *Log
	none.Add(Entry{Action: "nothing"}) // must not panic

	if err := os.WriteFile(path, []byte(`{"action":"cut o`), 0o600); err != nil {
		t.Fatal(err)
	}
	l := New(path)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { l.Add(Entry{Who: "@a:b", Action: "x\ny", Detail: strings.Repeat("é", 1000), Result: OK}) })
	}
	wg.Wait()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	if len(lines) != 21 {
		t.Fatalf("%d lines", len(lines))
	}
	for _, line := range lines[1:] {
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if e.Time.IsZero() || e.Action != "x\ny" || len(e.Detail) > maxField+10 {
			t.Errorf("%+v", e)
		}
	}
}
