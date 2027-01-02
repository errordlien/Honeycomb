package box

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestSeal(t *testing.T) {
	key := NewKey()
	read := func(sealed, key []byte) ([]byte, error) {
		r, err := Reader(bytes.NewReader(sealed), key)
		if err != nil {
			return nil, err
		}
		return io.ReadAll(r)
	}
	for _, size := range []int{0, 1, piece - 1, piece, piece + 1, 3 * piece, 3*piece + 5} {
		plain := bytes.Repeat([]byte("secret!"), size/7+1)[:size]
		var out bytes.Buffer
		w, err := Writer(&out, key)
		if err != nil {
			t.Fatal(err)
		}
		for rest := plain; len(rest) > 0; {
			n := min(len(rest), 10_007)
			w.Write(rest[:n])
			rest = rest[n:]
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		sealed := out.Bytes()
		if got, err := read(sealed, key); err != nil || !bytes.Equal(got, plain) {
			t.Error(size, "came back as", len(got), err)
		}
		if size > 6 && bytes.Contains(sealed, []byte("secret!")) {
			t.Error("readable")
		}
		if _, err := read(sealed, NewKey()); !errors.Is(err, ErrWrong) {
			t.Error("another key:", err)
		}
		// Cut anywhere, also between two pieces, or changed.
		for _, cut := range []int{0, 10, 36, 36 + piece + 16, len(sealed) - 1} {
			if cut < len(sealed) {
				if _, err := read(sealed[:cut], key); !errors.Is(err, ErrWrong) {
					t.Error(size, "cut at", cut, err)
				}
			}
		}
		sealed[len(sealed)/2] ^= 1
		if _, err := read(sealed, key); !errors.Is(err, ErrWrong) {
			t.Error("changed:", err)
		}
	}
	if _, err := Writer(io.Discard, []byte("short")); err == nil {
		t.Error("took a short key")
	}
}
