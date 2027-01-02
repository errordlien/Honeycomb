package tpm

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-tpm/tpm2"
	"github.com/google/go-tpm/tpm2/transport"
	"github.com/google/go-tpm/tpm2/transport/linuxudstpm"
)

// chip starts a TPM in software, with its memory in dir. CI has to have one.
func chip(t *testing.T, dir string) (transport.TPM, func()) {
	t.Helper()
	path, err := exec.LookPath("swtpm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("swtpm isn't installed")
		}
		t.Skip("needs swtpm")
	}
	// Short, as the path of a socket can't be long.
	short, err := os.MkdirTemp("", "tpm")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(short, "s")
	// Starting it makes the chip act as if the machine had just been turned on.
	run := exec.Command(path, "socket", "--tpm2", "--tpmstate", "dir="+dir, "--server", "type=unixio,path="+socket, "--flags", "not-need-init,startup-clear")
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	off := sync.OnceFunc(func() { run.Process.Kill(); run.Wait(); os.RemoveAll(short) })
	t.Cleanup(off)
	for range 100 {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var tpm transport.TPMCloser
	for range 50 {
		if tpm, err = linuxudstpm.Open(socket); err == nil {
			return tpm, off
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(err)
	return nil, nil
}

func measure(t *testing.T, tpm transport.TPM, pcr uint32, what string) {
	t.Helper()
	sum := bytes.Repeat([]byte(what), 32)[:32]
	_, err := tpm2.PCRExtend{
		PCRHandle: tpm2.AuthHandle{Handle: tpm2.TPMHandle(pcr), Auth: tpm2.PasswordAuth(nil)},
		Digests:   tpm2.TPMLDigestValues{Digests: []tpm2.TPMTHA{{HashAlg: tpm2.TPMAlgSHA256, Digest: sum}}},
	}.Execute(tpm)
	if err != nil {
		t.Fatal(err)
	}
}

func TestLockAndOpen(t *testing.T) {
	secret := bytes.Repeat([]byte("k"), 32)
	dir := t.TempDir()
	first, off := chip(t, dir)
	measure(t, first, 4, "usual")
	locked, err := Lock(first, secret)
	if err != nil {
		t.Fatal(err)
	}
	if locked.Bits != 256 || bytes.Contains(locked.Private, secret) || bytes.Contains(locked.Public, secret) {
		t.Errorf("locked with %d bits, or not at all", locked.Bits)
	}
	// More than once, or something is left behind in the chip.
	for range 5 {
		if got, err := Open(first, locked); err != nil || !bytes.Equal(got, secret) {
			t.Fatal(got, err)
		}
	}
	// What isn't about starting doesn't matter.
	measure(t, first, 10, "x")
	if _, err := Open(first, locked); err != nil {
		t.Fatal(err)
	}
	measure(t, first, 7, "x")
	if _, err := Open(first, locked); !errors.Is(err, ErrChanged) {
		t.Fatal("it opens on a machine that started differently:", err)
	}
	off()

	other, _ := chip(t, t.TempDir())
	measure(t, other, 4, "usual")
	if _, err := Open(other, locked); err == nil || errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "another chip") {
		t.Fatal("another chip:", err)
	}
	if _, err := Open(other, &Locked{Public: []byte("x"), Private: locked.Private, Bits: 256}); err == nil {
		t.Fatal("nonsense opens")
	}
	if _, err := Lock(other, make([]byte, MaxSecret+1)); err == nil {
		t.Fatal("too long a secret")
	}
}

func TestAfterRestart(t *testing.T) {
	secret := []byte("something short")
	dir := t.TempDir()
	first, off := chip(t, dir)
	measure(t, first, 4, "usual")
	locked, err := Lock(first, secret)
	if err != nil {
		t.Fatal(err)
	}
	tpm2.Shutdown{ShutdownType: tpm2.TPMSUClear}.Execute(first)
	off()
	again, _ := chip(t, dir)
	if _, err := Open(again, locked); !errors.Is(err, ErrChanged) {
		t.Fatal("before the usual start:", err)
	}
	measure(t, again, 4, "usual")
	if got, err := Open(again, locked); err != nil || !bytes.Equal(got, secret) {
		t.Fatal(got, err)
	}
}
