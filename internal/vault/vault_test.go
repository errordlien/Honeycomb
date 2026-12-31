package vault

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVault(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, 1<<20)
	ctx := context.Background()
	put := func(s *Store, name, was, data string) string {
		t.Helper()
		tag, err := s.Put("@a:x", "swarm", name, was, strings.NewReader(data), -1)
		if err != nil {
			t.Fatal(err)
		}
		return tag
	}
	one := put(s, "one", "", "1")
	if _, err := s.Put("@a:x", "swarm", "one", "", strings.NewReader("2"), 1); !errors.Is(err, ErrChanged) {
		t.Fatal("written over without knowing the version:", err)
	}
	two := put(s, "one", one, "22")
	if _, err := s.Put("@a:x", "swarm", "one", one, strings.NewReader(""), 0); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "../x", "a/b", "index.json", ".x", "A"} {
		if _, err := s.Put("@a:x", "swarm", bad, "", strings.NewReader(""), 0); !errors.Is(err, ErrName) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := s.Put("@a:x", "other", "one", "", strings.NewReader(""), 0); !errors.Is(err, ErrName) {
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
	go func() {
		time.Sleep(20 * time.Millisecond)
		s.Put("@a:x", "swarm", "three", "", strings.NewReader("3"), 1)
	}()
	if l, err = s.List(ctx, "@a:x", "swarm", l.At, 10*time.Second); err != nil || len(l.Items) != 2 {
		t.Fatal(l, err)
	}

	// After a restart, with something half written.
	sub, _ := filepath.Glob(filepath.Join(dir, "*", "swarm"))
	stray := filepath.Join(sub[0], "one.feed")
	os.WriteFile(stray, nil, 0o600)
	three := l.Items["three"].Tag
	os.Remove(filepath.Join(sub[0], "three."+three))
	s = New(dir, 1<<20)
	if l, _ := s.List(ctx, "@a:x", "swarm", "", 0); len(l.Items) != 1 {
		t.Fatal(l)
	}
	f, tag, err := s.Get("@a:x", "swarm", "one")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if data, _ := io.ReadAll(f); string(data) != "22" || tag != two {
		t.Fatal(string(data), tag)
	}
	if _, err := s.Put("@a:x", "swarm", "big", "", strings.NewReader(strings.Repeat("x", 1<<20)), -1); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}

	// A backup is a store of its own, whatever happens here afterwards.
	copied := filepath.Join(t.TempDir(), "copy")
	if err := s.Snapshot(copied); err != nil {
		t.Fatal(err)
	}
	put(s, "later", "", "x")
	if l, _ := New(copied, 1<<20).List(ctx, "@a:x", "swarm", "", 0); len(l.Items) != 1 || l.Items["one"].Tag != two {
		t.Fatal(l)
	}
	if err := New(filepath.Join(dir, "none"), 1).Snapshot(filepath.Join(copied, "none")); err != nil {
		t.Fatal(err)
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
	if files, _ := os.ReadDir(sub[0]); len(files) != 2 {
		t.Fatal(files)
	}
}

func TestVaultOverTheLimit(t *testing.T) {
	dir := t.TempDir()
	put := func(s *Store, was, data string) (string, error) {
		return s.Put("@a:x", "swarm", "one", was, strings.NewReader(data), -1)
	}
	tag, err := put(New(dir, 100), "", strings.Repeat("x", 90))
	if err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(dir, "incoming", "left")
	if err := os.WriteFile(left, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(dir, 50)
	if _, err := os.Stat(left); err == nil {
		t.Error("a cut-off upload is still there")
	}
	if _, err := put(s, tag, strings.Repeat("x", 91)); !errors.Is(err, ErrFull) {
		t.Error("grew over the limit:", err)
	}
	if _, err := put(s, tag, strings.Repeat("x", 80)); err != nil {
		t.Error("can't make it smaller:", err)
	}
}
