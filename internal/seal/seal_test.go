package seal

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealAndOpen(t *testing.T) {
	dir := t.TempDir()
	plain, sealed, out := filepath.Join(dir, "plain"), filepath.Join(dir, "sealed.age"), filepath.Join(dir, "out")
	want := bytes.Repeat([]byte("signing key and messages\n"), 20000)
	if err := os.WriteFile(plain, want, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(PasswordEnv, "correct horse battery")
	if err := Main([]string{"seal", sealed, "sh", "-c", `[ -z "$` + PasswordEnv + `" ] && cat "$0"`, plain}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(sealed)
	if bytes.Contains(raw, []byte("signing key")) || !bytes.HasPrefix(raw, []byte("age-encryption.org/v1")) {
		t.Error("not an encrypted age file")
	}
	open := func(file string) error { return Main([]string{"open", file, "sh", "-c", `cat > "$0"`, out}) }
	if err := open(sealed); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, want) {
		t.Error("the content changed")
	}
	// A command that stops reading early, as tar does, is fine.
	if err := Main([]string{"open", sealed, "sh", "-c", "head -c 10 >/dev/null"}); err != nil {
		t.Errorf("a command that stops early: %v", err)
	}

	cut := filepath.Join(dir, "cut.age")
	os.WriteFile(cut, raw[:len(raw)-100], 0o600)
	if err := open(cut); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("a file cut short: %v", err)
	}
	if err := Main([]string{"seal", sealed, "sh", "-c", "echo half; exit 3"}); err == nil {
		t.Error("a failing command went unnoticed while sealing")
	}
	os.WriteFile(sealed, raw, 0o600)
	if err := Main([]string{"open", sealed, "sh", "-c", "cat >/dev/null; exit 3"}); err == nil {
		t.Error("a failing command went unnoticed while opening")
	}
	t.Setenv(PasswordEnv, "something else")
	if err := open(sealed); !errors.Is(err, ErrPassword) {
		t.Errorf("a wrong password: %v", err)
	}
}
