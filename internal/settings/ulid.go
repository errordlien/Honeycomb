package settings

import (
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewULID returns a ULID: 48 bits of milliseconds then 80 random bits, in
// Crockford base32. MAS needs ULIDs for client and provider IDs.
func NewULID() string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	if _, err := rand.Read(b[6:]); err != nil {
		panic(err)
	}
	return encodeULID(b)
}

// StableULID returns the same ULID for the same name every time.
func StableULID(name string) string {
	b := sha256.Sum256([]byte(name))
	// A fixed date (1 January 2026), so it reads as an ordinary ULID.
	ms := uint64(1767225600000)
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	return encodeULID([16]byte(b[:16]))
}

func encodeULID(b [16]byte) string {
	// 128 bits -> 26 characters, 5 bits each, the first carrying 3.
	var out [26]byte
	var acc uint64
	bits := 0
	idx := 25
	for i := 15; i >= 0; i-- {
		acc |= uint64(b[i]) << bits
		bits += 8
		for bits >= 5 && idx >= 0 {
			out[idx] = crockford[acc&31]
			acc >>= 5
			bits -= 5
			idx--
		}
	}
	if idx >= 0 {
		out[idx] = crockford[acc&31]
	}
	return string(out[:])
}

// IsULID reports whether s looks like a ULID.
func IsULID(s string) bool {
	if len(s) != 26 || s[0] > '7' {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune(crockford, c) {
			return false
		}
	}
	return true
}
