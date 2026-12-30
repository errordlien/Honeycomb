package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVault(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	ctx := context.Background()
	put := func(s *Store, name, was, data string) string {
		t.Helper()
		tag, err := s.Put("@a:x", "swarm", name, was, []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		return tag
	}
	one := put(s, "one", "", "1")
	if _, err := s.Put("@a:x", "swarm", "one", "", []byte("2")); !errors.Is(err, ErrChanged) {
		t.Fatal("written over without knowing the version:", err)
	}
	two := put(s, "one", one, "22")
	if _, err := s.Put("@a:x", "swarm", "one", one, nil); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "../x", "a/b", "index.json", ".x", "A"} {
		if _, err := s.Put("@a:x", "swarm", bad, "", nil); !errors.Is(err, ErrName) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := s.Put("@a:x", "other", "one", "", nil); !errors.Is(err, ErrName) {
		t.Fatal(err)
	}
	if _, _, err := s.Get("@b:x", "swarm", "one"); !errors.Is(err, ErrMissing) {
		t.Fatal("another person's file:", err)
	}

	// Waits for a change, or until time's up.
	l, err := s.List(ctx, "@a:x", "swarm", "", 0)
	if err != nil || l.Items["one"] != (Item{two, 2}) || l.Used != 2 {
		t.Fatal(l, err)
	}
	if same, _ := s.List(ctx, "@a:x", "swarm", l.At, 10*time.Millisecond); same.At != l.At {
		t.Fatal("changed by itself")
	}
	go func() { time.Sleep(20 * time.Millisecond); s.Put("@a:x", "swarm", "three", "", []byte("3")) }()
	if l, err = s.List(ctx, "@a:x", "swarm", l.At, 10*time.Second); err != nil || len(l.Items) != 2 {
		t.Fatal(l, err)
	}

	// After a restart, with something half written.
	sub, _ := filepath.Glob(filepath.Join(dir, "*", "swarm"))
	stray := filepath.Join(sub[0], "one.feed")
	os.WriteFile(stray, nil, 0o600)
	three := l.Items["three"].Tag
	os.Remove(filepath.Join(sub[0], "three."+three))
	s = New(dir)
	if l, _ := s.List(ctx, "@a:x", "swarm", "", 0); len(l.Items) != 1 {
		t.Fatal(l)
	}
	if data, tag, err := s.Get("@a:x", "swarm", "one"); err != nil || string(data) != "22" || tag != two {
		t.Fatal(string(data), tag, err)
	}
	if _, err := os.Stat(stray); err == nil {
		t.Fatal("left behind")
	}
	if err := s.Delete("@a:x", "swarm", "one", one); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if err := s.Delete("@a:x", "swarm", "one", two); err != nil {
		t.Fatal(err)
	}
	if files, _ := os.ReadDir(sub[0]); len(files) != 1 {
		t.Fatal(files)
	}
}
