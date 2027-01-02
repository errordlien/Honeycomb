// Package tpm locks a small secret to this machine's security chip, a TPM 2.0,
// and to what the machine was started with. On another machine, or after
// starting this one with something else, the chip doesn't give it back.
//
// Nothing public-key protects what's on the disk: the chip wraps the secret with
// AES, under a seed that never leaves it. So a quantum computer doesn't help
// someone who has the disk.
package tpm

import (
	"errors"
	"fmt"

	"github.com/google/go-tpm/tpm2"
	"github.com/google/go-tpm/tpm2/transport"
)

// pcrs are what the secret is tied to: the firmware (0), its add-ons (2), what
// it starts (4) and Secure Boot's settings (7). They change with an update of
// those, and then the secret has to be locked again.
var pcrs = []uint{0, 2, 4, 7}

// MaxSecret is what fits in one locked object.
const MaxSecret = 64

// Locked is a secret only this chip opens. It may be read by anyone.
type Locked struct {
	Public  []byte `json:"public"`
	Private []byte `json:"private"`
	// Bits is how long the key is that the chip wrapped it with.
	Bits int `json:"bits"`
}

// ErrChanged is for a machine that started with something else than when the
// secret was locked.
var ErrChanged = errors.New("the machine started differently from when this was locked, as after an update of its firmware")

func selection() tpm2.TPMLPCRSelection {
	return tpm2.TPMLPCRSelection{PCRSelections: []tpm2.TPMSPCRSelection{{Hash: tpm2.TPMAlgSHA256, PCRSelect: tpm2.PCClientCompatible.PCRs(pcrs...)}}}
}

// parent makes the chip's storage key, which is the same each time.
func parent(t transport.TPM, bits int) (*tpm2.CreatePrimaryResponse, func(), error) {
	template := tpm2.ECCSRKTemplate
	template.Parameters = tpm2.NewTPMUPublicParms(tpm2.TPMAlgECC, &tpm2.TPMSECCParms{
		Symmetric: tpm2.TPMTSymDefObject{
			Algorithm: tpm2.TPMAlgAES,
			KeyBits:   tpm2.NewTPMUSymKeyBits(tpm2.TPMAlgAES, tpm2.TPMKeyBits(bits)),
			Mode:      tpm2.NewTPMUSymMode(tpm2.TPMAlgAES, tpm2.TPMAlgCFB),
		},
		CurveID: tpm2.TPMECCNistP256,
	})
	made, err := tpm2.CreatePrimary{PrimaryHandle: tpm2.TPMRHOwner, InPublic: tpm2.New2B(template)}.Execute(t)
	if err != nil {
		return nil, nil, err
	}
	return made, func() { tpm2.FlushContext{FlushHandle: made.ObjectHandle}.Execute(t) }, nil
}

// private is a session whose contents can't be read on the way to the chip.
func private(made *tpm2.CreatePrimaryResponse, way func() tpm2.AuthOption) ([]tpm2.AuthOption, error) {
	public, err := made.OutPublic.Contents()
	if err != nil {
		return nil, err
	}
	return []tpm2.AuthOption{tpm2.Salted(made.ObjectHandle, *public), way()}, nil
}

// digest is the rule for opening: the machine has to be as it is now.
func digest(t transport.TPM) (tpm2.TPM2BDigest, error) {
	read, err := tpm2.PCRRead{PCRSelectionIn: selection()}.Execute(t)
	if err != nil {
		return tpm2.TPM2BDigest{}, err
	}
	if len(read.PCRValues.Digests) != len(pcrs) {
		return tpm2.TPM2BDigest{}, errors.New("the chip doesn't keep SHA-256 measurements of how the machine started")
	}
	sess, done, err := tpm2.PolicySession(t, tpm2.TPMAlgSHA256, 16, tpm2.Trial())
	if err != nil {
		return tpm2.TPM2BDigest{}, err
	}
	defer done()
	if _, err := (tpm2.PolicyPCR{PolicySession: sess.Handle(), Pcrs: selection()}).Execute(t); err != nil {
		return tpm2.TPM2BDigest{}, err
	}
	rule, err := tpm2.PolicyGetDigest{PolicySession: sess.Handle()}.Execute(t)
	if err != nil {
		return tpm2.TPM2BDigest{}, err
	}
	return rule.PolicyDigest, nil
}

// Lock locks secret to this chip and how the machine started.
func Lock(t transport.TPM, secret []byte) (*Locked, error) {
	if len(secret) == 0 || len(secret) > MaxSecret {
		return nil, fmt.Errorf("a secret is 1 to %d bytes", MaxSecret)
	}
	rule, err := digest(t)
	if err != nil {
		return nil, err
	}
	// Some chips only have the shorter one, which is still safe.
	var problem error
	for _, bits := range []int{256, 128} {
		locked, err := lock(t, secret, rule, bits)
		if err == nil {
			return locked, nil
		}
		problem = err
	}
	return nil, problem
}

func lock(t transport.TPM, secret []byte, rule tpm2.TPM2BDigest, bits int) (*Locked, error) {
	under, done, err := parent(t, bits)
	if err != nil {
		return nil, err
	}
	defer done()
	hide, err := private(under, func() tpm2.AuthOption { return tpm2.AESEncryption(128, tpm2.EncryptIn) })
	if err != nil {
		return nil, err
	}
	made, err := tpm2.Create{
		ParentHandle: tpm2.AuthHandle{Handle: under.ObjectHandle, Name: under.Name, Auth: tpm2.HMAC(tpm2.TPMAlgSHA256, 16, hide...)},
		InSensitive:  tpm2.TPM2BSensitiveCreate{Sensitive: &tpm2.TPMSSensitiveCreate{Data: tpm2.NewTPMUSensitiveCreate(&tpm2.TPM2BSensitiveData{Buffer: secret})}},
		InPublic: tpm2.New2B(tpm2.TPMTPublic{
			Type:    tpm2.TPMAlgKeyedHash,
			NameAlg: tpm2.TPMAlgSHA256,
			// Only the rule opens it, not a password.
			ObjectAttributes: tpm2.TPMAObject{FixedTPM: true, FixedParent: true, NoDA: true},
			AuthPolicy:       rule,
		}),
	}.Execute(t)
	if err != nil {
		return nil, err
	}
	return &Locked{Public: tpm2.Marshal(made.OutPublic), Private: tpm2.Marshal(made.OutPrivate), Bits: bits}, nil
}

// Open gives the secret back, if this is the chip it was locked with and the
// machine started the same way.
func Open(t transport.TPM, locked *Locked) ([]byte, error) {
	if locked.Bits != 128 && locked.Bits != 256 {
		return nil, errors.New("that isn't something a chip locked")
	}
	public, err := tpm2.Unmarshal[tpm2.TPM2BPublic](locked.Public)
	if err != nil {
		return nil, err
	}
	sealed, err := tpm2.Unmarshal[tpm2.TPM2BPrivate](locked.Private)
	if err != nil {
		return nil, err
	}
	under, done, err := parent(t, locked.Bits)
	if err != nil {
		return nil, err
	}
	defer done()
	loaded, err := tpm2.Load{ParentHandle: tpm2.AuthHandle{Handle: under.ObjectHandle, Name: under.Name, Auth: tpm2.PasswordAuth(nil)}, InPrivate: *sealed, InPublic: *public}.Execute(t)
	if err != nil {
		return nil, fmt.Errorf("it was locked with another chip, or this one was cleared: %w", err)
	}
	defer tpm2.FlushContext{FlushHandle: loaded.ObjectHandle}.Execute(t)
	hide, err := private(under, func() tpm2.AuthOption { return tpm2.AESEncryption(128, tpm2.EncryptOut) })
	if err != nil {
		return nil, err
	}
	same := tpm2.Policy(tpm2.TPMAlgSHA256, 16, func(t transport.TPM, session tpm2.TPMISHPolicy, _ tpm2.TPM2BNonce) error {
		_, err := tpm2.PolicyPCR{PolicySession: session, Pcrs: selection()}.Execute(t)
		return err
	}, hide...)
	out, err := tpm2.Unseal{ItemHandle: tpm2.AuthHandle{Handle: loaded.ObjectHandle, Name: loaded.Name, Auth: same}}.Execute(t)
	if errors.Is(err, tpm2.TPMRCPolicyFail) {
		return nil, ErrChanged
	}
	if err != nil {
		return nil, err
	}
	return out.OutData.Buffer, nil
}
