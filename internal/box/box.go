// Package box encrypts files that are written and read from start to end, such
// as what a browser keeps. Each has its own key, made from the one it's given,
// and is in pieces that only fit in their own place: AES-256-GCM, which a quantum
// computer doesn't break. A file that was cut short or changed doesn't open.
package box

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
)

const (
	magic = "HCS1"
	piece = 64 << 10
)

// ErrWrong is for a file that another key made, or that was changed.
var ErrWrong = errors.New("it doesn't open with this key")

// NewKey makes one.
func NewKey() []byte {
	key := make([]byte, 32)
	rand.Read(key)
	return key
}

func open(key, salt []byte) (cipher.AEAD, error) {
	if len(key) < 32 {
		return nil, errors.New("that key is too short")
	}
	own, err := hkdf.Key(sha256.New, key, salt, "honeycomb file", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(own)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// nonce is the piece's place, and whether it's the last.
func nonce(n uint64, last bool) []byte {
	out := make([]byte, 12)
	binary.BigEndian.PutUint64(out[3:], n)
	if last {
		out[11] = 1
	}
	return out
}

type writer struct {
	to   io.Writer
	aead cipher.AEAD
	held []byte
	n    uint64
}

// Writer encrypts what's written to it. Only Close makes the file whole.
func Writer(to io.Writer, key []byte) (io.WriteCloser, error) {
	salt := make([]byte, 32)
	rand.Read(salt)
	aead, err := open(key, salt)
	if err != nil {
		return nil, err
	}
	if _, err := to.Write(append([]byte(magic), salt...)); err != nil {
		return nil, err
	}
	return &writer{to: to, aead: aead, held: make([]byte, 0, piece+aead.Overhead())}, nil
}

func (w *writer) flush(last bool) error {
	_, err := w.to.Write(w.aead.Seal(w.held[:0], nonce(w.n, last), w.held, nil))
	w.held, w.n = w.held[:0], w.n+1
	return err
}

func (w *writer) Write(data []byte) (int, error) {
	done := 0
	for done < len(data) {
		// Not before there's more, as the last one is marked.
		if len(w.held) == piece {
			if err := w.flush(false); err != nil {
				return done, err
			}
		}
		n := min(piece-len(w.held), len(data)-done)
		w.held = append(w.held, data[done:done+n]...)
		done += n
	}
	return done, nil
}

func (w *writer) Close() error { return w.flush(true) }

type reader struct {
	from *bufio.Reader
	aead cipher.AEAD
	buf  []byte
	left []byte
	n    uint64
	last bool
}

// Reader decrypts a file. It says ErrWrong at once if the key is another's.
func Reader(from io.Reader, key []byte) (io.Reader, error) {
	head := make([]byte, len(magic)+32)
	if _, err := io.ReadFull(from, head); err != nil || string(head[:len(magic)]) != magic {
		return nil, ErrWrong
	}
	aead, err := open(key, head[len(magic):])
	if err != nil {
		return nil, err
	}
	r := &reader{from: bufio.NewReaderSize(from, piece), aead: aead, buf: make([]byte, piece+aead.Overhead())}
	return r, r.next()
}

func (r *reader) next() error {
	n, err := io.ReadFull(r.from, r.buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return err
	}
	_, err = r.from.Peek(1)
	r.last = errors.Is(err, io.EOF)
	if r.left, err = r.aead.Open(r.buf[:0], nonce(r.n, r.last), r.buf[:n], nil); err != nil {
		r.left = nil
		return ErrWrong
	}
	r.n++
	return nil
}

func (r *reader) Read(to []byte) (int, error) {
	for len(r.left) == 0 {
		if r.last {
			return 0, io.EOF
		}
		if err := r.next(); err != nil {
			return 0, err
		}
	}
	n := copy(to, r.left)
	r.left = r.left[n:]
	return n, nil
}
