package settings

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
)

// NewMASSecrets returns fresh secrets for MAS: an encryption key, signing
// keys (RSA for compatibility, P-256 for smaller tokens), the secret MAS and
// Synapse share, a database password and Honeycomb's own client.
func NewMASSecrets() (MASSecrets, error) {
	enc := make([]byte, 32)
	if _, err := rand.Read(enc); err != nil {
		return MASSecrets{}, err
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return MASSecrets{}, err
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return MASSecrets{}, err
	}
	ecDER, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		return MASSecrets{}, err
	}
	return MASSecrets{
		Encryption: hex.EncodeToString(enc),
		Keys: []string{
			string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})),
			string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER})),
		},
		MatrixSecret: RandomString(48),
		DBPassword:   RandomString(32),
		ClientID:     NewULID(),
		ClientSecret: RandomString(48),
	}, nil
}

// HasMASSecrets reports whether MAS secrets were generated already.
func (a Auth) HasMASSecrets() bool { return a.Secrets.Encryption != "" && len(a.Secrets.Keys) > 0 }
