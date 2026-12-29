package ai

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
)

// What opens a person's encrypted chats is locked with their API keys, so
// the files on the server aren't enough to read anything.
//
// Every key has a seed made from its secret, and the seed gives a key pair.
// The public half is stored, so the message keys can be locked to a key that
// was made earlier and isn't at hand. The secret isn't stored anywhere:
// opening the lock takes a request that brings it. Apps that signed in with
// OAuth don't have the API key, so their tokens each carry its seed, wrapped
// with the token itself.
//
// The key pair is a post-quantum hybrid (ML-KEM-768 with X25519).

func kem() hpke.KEM { return hpke.MLKEM768X25519() }

func derive(secret, use string) []byte {
	// Only fails for absurd lengths.
	k, err := hkdf.Key(sha256.New, []byte(secret), nil, use, 32)
	if err != nil {
		panic(err)
	}
	return k
}

// seedOf is the seed of an API key.
func seedOf(secret string) []byte { return derive(secret, "honeycomb ai key v1") }

func publicOf(seed []byte) ([]byte, error) {
	k, err := kem().DeriveKeyPair(seed)
	if err != nil {
		return nil, err
	}
	return k.PublicKey().Bytes(), nil
}

// chatKeys is what opens a person's encrypted chats.
type chatKeys struct {
	// PickleKey opens the message keys in the session's database.
	PickleKey string `json:"pickleKey"`
	// BackupKey opens the person's online key backup, for older messages.
	BackupKey []byte `json:"backupKey,omitempty"`
}

// lockInfo ties a lock to one session, so it can't be moved to another.
func lockInfo(user, device string) []byte {
	return []byte("honeycomb ai chats v1\n" + user + "\n" + device)
}

// lock seals the chat keys so that only the API key behind public opens them.
func (c chatKeys) lock(public []byte, user, device string) ([]byte, error) {
	pub, err := kem().NewPublicKey(public)
	if err != nil {
		return nil, err
	}
	plain, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	return hpke.Seal(pub, hpke.HKDFSHA256(), hpke.AES256GCM(), lockInfo(user, device), plain)
}

var errNoSeed = errors.New("the sign-in doesn't carry its key")

func unlock(seed, locked []byte, user, device string) (c chatKeys, err error) {
	if len(seed) == 0 {
		return c, errNoSeed
	}
	k, err := kem().DeriveKeyPair(seed)
	if err != nil {
		return c, err
	}
	plain, err := hpke.Open(k, hpke.HKDFSHA256(), hpke.AES256GCM(), lockInfo(user, device), locked)
	if err != nil {
		return c, fmt.Errorf("opening the message keys: %w", err)
	}
	return c, json.Unmarshal(plain, &c)
}

func tokenCipher(token string) cipher.AEAD {
	block, err := aes.NewCipher(derive(token, "honeycomb ai token v1"))
	if err != nil {
		panic(err) // the key is always 32 bytes
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return g
}

func wrapSeed(token string, seed []byte) []byte {
	if len(seed) == 0 {
		return nil
	}
	g := tokenCipher(token)
	nonce := make([]byte, g.NonceSize())
	rand.Read(nonce)
	return g.Seal(nonce, nonce, seed, nil)
}

// unwrapSeed returns nil when the token doesn't fit.
func unwrapSeed(token string, wrapped []byte) []byte {
	g := tokenCipher(token)
	if len(wrapped) < g.NonceSize() {
		return nil
	}
	seed, err := g.Open(nil, wrapped[:g.NonceSize()], wrapped[g.NonceSize():], nil)
	if err != nil {
		return nil
	}
	return seed
}
