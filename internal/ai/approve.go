package ai

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/backup"
	"maunium.net/go/mautrix/crypto/verificationhelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Instead of typing their recovery key, people can approve AI access from an
// app they're already signed in to, the way they'd verify a new phone: both
// sides show the same emoji, the app signs the new device and then hands over
// the key to the message backup.

// approvalTTL is as long as other apps show the request.
const approvalTTL = 10 * time.Minute

// Emoji is one of the seven to compare.
type Emoji struct {
	Symbol string `json:"symbol"`
	Name   string `json:"name"`
}

// Approval is a request to another device, as the My account page shows it.
type Approval struct {
	// State is waiting, compare, confirmed, finishing, done or failed.
	State   string  `json:"state"`
	Emoji   []Emoji `json:"emoji,omitempty"`
	Problem string  `json:"problem,omitempty"`
}

// approval is the running side of it. It's also the verification library's
// set of callbacks.
type approval struct {
	a      *account
	helper *verificationhelper.VerificationHelper
	ctx    context.Context
	cancel context.CancelFunc
	// result gets nil once the other device agreed, or what went wrong.
	result chan error

	mu  sync.Mutex
	txn id.VerificationTransactionID
	now Approval
}

func (p *approval) set(v Approval) {
	p.mu.Lock()
	p.now = v
	p.mu.Unlock()
}

func (p *approval) ours(txn id.VerificationTransactionID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.txn != "" && p.txn == txn
}

func (p *approval) finish(err error) {
	select {
	case p.result <- err:
	default: // only the first counts
	}
}

// VerificationRequested ignores requests from others: this device only asks.
func (p *approval) VerificationRequested(context.Context, id.VerificationTransactionID, id.UserID, id.DeviceID) {
}

func (p *approval) VerificationReady(_ context.Context, txn id.VerificationTransactionID, _ id.DeviceID, emoji, _ bool, _ *verificationhelper.QRCode) {
	if !p.ours(txn) {
		return
	}
	if !emoji {
		p.finish(errors.New("that app can't compare emoji. Use another one, or your recovery key"))
		return
	}
	// The helper still holds its lock during callbacks.
	go func() {
		if err := p.helper.StartSAS(p.ctx, txn); err != nil {
			// Fine when the other side started first. Otherwise nothing
			// more happens and the request times out.
			log.Printf("AI access for %s: starting the emoji comparison: %v", p.a.sess.User, err)
		}
	}()
}

func (p *approval) VerificationCancelled(_ context.Context, txn id.VerificationTransactionID, code event.VerificationCancelCode, reason string) {
	if !p.ours(txn) {
		return
	}
	log.Printf("AI access for %s: approval ended: %s %s", p.a.sess.User, code, reason)
	switch code {
	case event.VerificationCancelCodeUser:
		p.finish(errors.New("the request was declined on your other device"))
	case event.VerificationCancelCodeTimeout:
		p.finish(errApprovalTimeout)
	case event.VerificationCancelCodeSASMismatch:
		p.finish(errMismatch)
	default:
		p.finish(errors.New("your other device ended the request. Try again, or use your recovery key"))
	}
}

func (p *approval) VerificationDone(_ context.Context, txn id.VerificationTransactionID, _ event.VerificationMethod) {
	if p.ours(txn) {
		p.finish(nil)
	}
}

func (p *approval) ShowSAS(_ context.Context, txn id.VerificationTransactionID, symbols []rune, names []string, _ []int) {
	if !p.ours(txn) {
		return
	}
	if len(symbols) == 0 || len(symbols) != len(names) {
		p.finish(errors.New("that app can't compare emoji. Use another one, or your recovery key"))
		return
	}
	v := Approval{State: "compare"}
	for i, r := range symbols {
		v.Emoji = append(v.Emoji, Emoji{Symbol: string(r), Name: names[i]})
	}
	p.set(v)
}

var (
	errApprovalTimeout = errors.New("nobody answered on your other devices in time")
	errMismatch        = errors.New("the emoji didn't match, so nothing was opened. Try again, and check who else is signed in to your account if it keeps happening")
)

// toDeviceOnly satisfies the verification helper, which insists on a crypto
// helper but only uses it for verifying inside a chat.
type toDeviceOnly struct{ mautrix.CryptoHelper }

func (s *Service) approvalOf(user string) *Approval {
	s.mu.Lock()
	p := s.pending[user]
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.now
	return &v
}

// dropApproval ends a request that's under way and forgets a finished one.
func (s *Service) dropApproval(user string) {
	s.mu.Lock()
	p := s.pending[user]
	delete(s.pending, user)
	s.mu.Unlock()
	if p != nil {
		p.cancel()
	}
}

// StartApproval asks the person's other devices to let AI access read
// encrypted chats, for the API keys they have now.
func (s *Service) StartApproval(ctx context.Context, user string) error {
	if err := s.canOpen(user); err != nil {
		return err
	}
	defer s.lockUser(user)()
	s.dropApproval(user)
	current, err := s.owner(user)
	if err != nil {
		return err
	}
	master, _, _, err := current.ownKeys(ctx)
	if err != nil {
		return friendly(err)
	}
	if master == "" {
		return errors.New("encryption isn't set up on your account yet. Set it up in Nectar under Settings, Encryption, then come back")
	}
	a, err := s.newDevice(ctx, user)
	if err != nil {
		return friendly(err)
	}
	p := &approval{a: a, result: make(chan error, 1), now: Approval{State: "waiting"}}
	if err := s.ask(ctx, p, current.cli.DeviceID); err != nil {
		if p.cancel != nil {
			p.cancel()
		}
		s.discard(a)
		return friendly(err)
	}
	s.mu.Lock()
	s.pending[user] = p
	s.mu.Unlock()
	go s.await(p)
	return nil
}

// ask publishes the new device's keys and sends the request. old is the AI
// device in use so far, which can't answer.
func (s *Service) ask(ctx context.Context, p *approval, old id.DeviceID) error {
	a := p.a
	if err := a.mach.ShareKeys(ctx, -1); err != nil {
		return fmt.Errorf("publishing the device's keys: %w", err)
	}
	if err := a.shareFallback(ctx); err != nil {
		return fmt.Errorf("publishing the device's keys: %w", err)
	}
	devices, err := a.mach.FetchKeys(ctx, []id.UserID{a.cli.UserID}, true)
	if err != nil {
		return err
	}
	others := 0
	for d := range devices[a.cli.UserID] {
		if d != a.cli.DeviceID && d != old {
			others++
		}
	}
	if others == 0 {
		return errors.New("you aren't signed in to another app that could approve this. Use your recovery key instead")
	}
	a.cli.Crypto = toDeviceOnly{}
	p.helper = verificationhelper.NewVerificationHelper(a.cli, a.mach, nil, p, false, false, true)
	p.ctx, p.cancel = context.WithTimeout(context.Background(), approvalTTL)
	a.startSync(func() { err = p.helper.Init(p.ctx) })
	if err != nil {
		return err
	}
	txn, err := p.helper.StartVerification(ctx, a.cli.UserID)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.txn = txn
	p.mu.Unlock()
	return nil
}

// ConfirmApproval is the person saying whether the emoji are the same.
func (s *Service) ConfirmApproval(ctx context.Context, user string, same bool) error {
	s.mu.Lock()
	p := s.pending[user]
	s.mu.Unlock()
	if p == nil {
		return errors.New("that request is over; start again")
	}
	p.mu.Lock()
	txn, ready := p.txn, p.now.State == "compare"
	if ready && same {
		p.now.State = "confirmed"
	}
	p.mu.Unlock()
	if !ready {
		return errors.New("there's nothing to compare yet")
	}
	if !same {
		// Tell the other device first, because finishing signs this one out.
		// The card shows what happened, even if telling it fails.
		if err := p.helper.CancelVerification(ctx, txn, event.VerificationCancelCodeSASMismatch, "The emoji didn't match"); err != nil {
			log.Printf("AI access for %s: cancelling the approval: %v", user, err)
		}
		p.finish(errMismatch)
		return nil
	}
	if err := p.helper.ConfirmSAS(ctx, txn); err != nil {
		p.finish(err)
		return friendly(err)
	}
	return nil
}

// CancelApproval withdraws the request.
func (s *Service) CancelApproval(ctx context.Context, user string) {
	s.mu.Lock()
	p := s.pending[user]
	s.mu.Unlock()
	if p == nil {
		return
	}
	p.mu.Lock()
	txn, running := p.txn, p.now.State == "waiting" || p.now.State == "compare"
	p.mu.Unlock()
	if running {
		// So the other apps stop showing it.
		_ = p.helper.CancelVerification(ctx, txn, event.VerificationCancelCodeUser, "Cancelled in Honeycomb")
	}
	s.dropApproval(user)
}

// await sees a request through to its end.
func (s *Service) await(p *approval) {
	defer p.cancel()
	var err error
	select {
	case err = <-p.result:
	case <-p.ctx.Done():
		err = errApprovalTimeout
	}
	if err == nil {
		p.set(Approval{State: "finishing"})
		err = s.approved(p)
	}
	end := Approval{State: "done"}
	if err != nil {
		s.discard(p.a)
		end = Approval{State: "failed", Problem: friendly(err).Error()}
	}
	// Keep only the outcome. The rest of p can open the chats.
	s.mu.Lock()
	defer s.mu.Unlock()
	if user := p.a.sess.User; s.pending[user] == p {
		s.pending[user] = &approval{now: end, cancel: func() {}}
	}
}

// approved finishes the setup once the emoji matched on both sides.
func (s *Service) approved(p *approval) error {
	ctx, cancel := context.WithTimeout(p.ctx, 2*time.Minute)
	defer cancel()
	// The other device signs this one right after the comparison.
	for try := 0; ; try++ {
		verified, _, err := p.a.current(ctx)
		if verified {
			break
		}
		if try == 30 || ctx.Err() != nil {
			if err != nil {
				return err
			}
			return errors.New("your other device didn't verify AI access. It may not be verified itself; use your recovery key instead")
		}
		time.Sleep(time.Second)
	}
	backupKey, hasBackup, err := p.a.askBackupKey(ctx)
	if err != nil {
		return err
	}
	defer s.lockUser(p.a.sess.User)()
	// The keys may have been deleted, or the request cancelled, meanwhile.
	if err := p.ctx.Err(); err != nil {
		return errApprovalTimeout
	}
	if err := s.requireOn(); err != nil {
		return err
	}
	if old, err := s.readSession(p.a.sess.User); err == nil && len(old.Locked) > 0 && hasBackup && backupKey == nil {
		// Replacing what works would lose the older messages.
		return errors.New("your other device didn't hand over the key to your older messages, so nothing was changed. Try another device, or use your recovery key")
	}
	return s.adopt(ctx, p.a, backupKey)
}

// askBackupKey asks the person's verified devices for the key to the online
// key backup, if there is one. The key is nil when no device has it: new
// messages can be read without it.
func (a *account) askBackupKey(ctx context.Context) (key []byte, hasBackup bool, err error) {
	v, err := a.cli.GetKeyBackupLatestVersion(ctx)
	if errors.Is(err, mautrix.MNotFound) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	var found []byte
	// Apps ignore the request until they've noticed that this device is
	// verified, so ask a few times.
	for range 4 {
		err = a.mach.GetOrRequestSecret(ctx, id.SecretMegolmBackupV1, func(secret string) (bool, error) {
			raw, err := base64.RawStdEncoding.DecodeString(trimmed(id.Ed25519(secret)))
			if err != nil {
				return false, nil
			}
			key, err := backup.MegolmBackupKeyFromBytes(raw)
			if err != nil || backupPublic(key) != trimmed(v.AuthData.PublicKey) {
				return false, nil
			}
			found = raw
			return true, nil
		}, 8*time.Second)
		if err == nil {
			return found, true, nil
		} else if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return nil, true, err
		}
	}
	return nil, true, nil
}
