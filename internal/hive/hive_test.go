package hive

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"maunium.net/go/mautrix/crypto/ssss"
)

// The vectors are what the other apps check their own code against, so a
// change to them is a change to the format.
var update = flag.Bool("update", false, "write new vectors")

const (
	vectorsPath = "../../docs/settings-sync-vectors.json"
	secretName  = "net.hive.settings.key"
)

type vectors struct {
	Merge []struct {
		Name     string          `json:"name"`
		A        json.RawMessage `json:"a"`
		B        json.RawMessage `json:"b"`
		Expected json.RawMessage `json:"expected"`
	} `json:"merge"`
	Sealed        sealedVector  `json:"sealed"`
	SecretStorage storageVector `json:"secretStorage"`
}

type sealedVector struct {
	SettingsKey string `json:"settingsKey"`
	KeyID       string `json:"keyId"`
	UserID      string `json:"userId"`
	Type        string `json:"type"`
	EntryKey    string `json:"entryKey"`
	At          int64  `json:"at"`
	By          string `json:"by"`
	Plaintext   string `json:"plaintext"`
	Sealed      string `json:"sealed"`
}

type storageVector struct {
	RecoveryKey    string                                `json:"recoveryKey"`
	KeyID          string                                `json:"keyId"`
	KeyDescription json.RawMessage                       `json:"keyDescription"`
	Secret         ssss.EncryptedAccountDataEventContent `json:"secret"`
	SettingsKey    string                                `json:"settingsKey"`
}

var b64 = base64.RawStdEncoding

func (v sealedVector) gcm(t *testing.T) (cipher.AEAD, []byte) {
	t.Helper()
	key, err := b64.DecodeString(v.SettingsKey)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	return gcm, fmt.Appendf(nil, "net.hive.settings\n%s\n%s\n%s\n%d\n%s", v.UserID, v.Type, v.EntryKey, v.At, v.By)
}

func keyID(t *testing.T, settingsKey string) string {
	t.Helper()
	key, err := b64.DecodeString(settingsKey)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:4])
}

func load(t *testing.T) (v vectors) {
	t.Helper()
	data, err := os.ReadFile(vectorsPath)
	if err == nil {
		err = json.Unmarshal(data, &v)
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestUpdateVectors(t *testing.T) {
	if !*update {
		t.Skip("only with -update")
	}
	v := load(t)
	secret := make([]byte, 32)
	rand.Read(secret)
	v.Sealed = sealedVector{
		SettingsKey: b64.EncodeToString(secret), UserID: "@ada:example.org", Type: Prefix + "swarm",
		EntryKey: "provider/7c9e6679", At: 1767100000000, By: "k3j9x0ab2m5q7r1t",
		Plaintext: `{"name":"Café AI","url":"https://api.example.org/v1","key":"not-a-real-key"}`,
	}
	v.Sealed.KeyID = keyID(t, v.Sealed.SettingsKey)
	gcm, aad := v.Sealed.gcm(t)
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	v.Sealed.Sealed = b64.EncodeToString(gcm.Seal(nonce, nonce, []byte(v.Sealed.Plaintext), aad))

	key, err := ssss.NewKey("")
	if err != nil {
		t.Fatal(err)
	}
	desc, err := json.Marshal(key.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	v.SecretStorage = storageVector{
		RecoveryKey: key.RecoveryKey(), KeyID: key.ID, KeyDescription: desc, SettingsKey: v.Sealed.SettingsKey,
		// Encrypt stores the bytes as base64 text, so it gets them raw.
		Secret: ssss.EncryptedAccountDataEventContent{Encrypted: map[string]ssss.EncryptedKeyData{
			key.ID: key.Encrypt(secretName, secret),
		}},
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vectorsPath, append(out, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func parse(t *testing.T, raw json.RawMessage) Doc {
	t.Helper()
	d, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func same(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var x, y any
	if err := errors.Join(json.Unmarshal(a, &x), json.Unmarshal(b, &y)); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

func TestMergeVectors(t *testing.T) {
	v := load(t)
	if len(v.Merge) == 0 {
		t.Fatal("no vectors")
	}
	for _, c := range v.Merge {
		a, b := parse(t, c.A), parse(t, c.B)
		for _, m := range []Doc{Merge(a, b), Merge(b, a), Merge(Merge(a, b), b)} {
			got, err := m.Encode()
			if err != nil {
				t.Fatal(err)
			}
			if !same(t, got, c.Expected) {
				t.Errorf("%s: got %s", c.Name, got)
			}
			if !m.Has(a) || !m.Has(b) {
				t.Errorf("%s: something got lost", c.Name)
			}
		}
	}
}

func TestSealedVector(t *testing.T) {
	v := load(t).Sealed
	if got := keyID(t, v.SettingsKey); got != v.KeyID {
		t.Errorf("key id %s, want %s", got, v.KeyID)
	}
	open := func(v sealedVector) (string, error) {
		gcm, aad := v.gcm(t)
		data, err := b64.DecodeString(v.Sealed)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], aad)
		return string(plain), err
	}
	if got, err := open(v); err != nil || got != v.Plaintext {
		t.Errorf("got %q, %v", got, err)
	}
	// Moved to another place, it must not open.
	moved := v
	moved.EntryKey = "provider/other"
	if _, err := open(moved); err == nil {
		t.Error("opened under another entry")
	}
	later := v
	later.At++
	if _, err := open(later); err == nil {
		t.Error("opened with another time")
	}
}

func TestSecretStorageVector(t *testing.T) {
	v := load(t).SecretStorage
	var meta ssss.KeyMetadata
	if err := json.Unmarshal(v.KeyDescription, &meta); err != nil {
		t.Fatal(err)
	}
	key, err := meta.VerifyRecoveryKey(v.KeyID, v.RecoveryKey)
	if err != nil {
		t.Fatal(err)
	}
	// mautrix does the base64 of what's stored itself, both ways.
	got, err := v.Secret.Decrypt(secretName, key)
	if err != nil || b64.EncodeToString(got) != v.SettingsKey {
		t.Errorf("got %x, %v", got, err)
	}
}

func TestSet(t *testing.T) {
	d := parse(t, nil)
	d, err := d.Set("theme", "dark", 100)
	if err != nil {
		t.Fatal(err)
	}
	// A clock that's behind still wins over what the person saw.
	d, err = d.Set("theme", "light", 50)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if !d.Get("theme", &got) || got != "light" {
		t.Errorf("got %q", got)
	}
	if d.Get("missing", &got) || d.Get("theme", new(int)) {
		t.Error("found something that isn't there")
	}
	null := parse(t, json.RawMessage(`{"entries":{"theme":{"value":null,"at":1,"by":"aaaaaaaa"}}}`))
	if null.Get("theme", &got) {
		t.Error("null counts as set")
	}
	raw, err := d.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if again := parse(t, raw); !again.Has(d) || !d.Has(again) {
		t.Error("encoding changed it")
	}
	big, err := d.Set("big", strings.Repeat("x", maxSize), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := big.Encode(); err == nil {
		t.Error("too big, but encoded")
	}
}

func TestParseNewer(t *testing.T) {
	if _, err := Parse([]byte(`{"version":2,"entries":{}}`)); !errors.Is(err, ErrNewer) {
		t.Errorf("got %v", err)
	}
	if _, err := Parse([]byte(`[]`)); err == nil {
		t.Error("read a list")
	}
}
