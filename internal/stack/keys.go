package stack

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/tpm"
)

// What opens people's assistants after Swarm restarts. Swarm encrypts what it
// keeps for each person with a key that isn't on the disk, so without this
// every update would lock everyone out until one of their apps lets it in.
//
// Honeycomb holds it in memory, which does for a restart of either of the two.
// For when the machine was off, it's also on the disk, encrypted with a key that
// only this machine's security chip gives back. Without a chip, or if that
// refuses, people's apps open theirs as they come by, and this starts afresh.

// Keys holds on to those.
type Keys struct {
	path string
	// ask puts a question to the chip.
	ask func(context.Context, tpm.Question) (tpm.Answer, error)

	// writing is held while the file is being changed, which can wait for the chip.
	writing sync.Mutex
	// saving is for tests, to wait for what Set leaves running.
	saving sync.WaitGroup
	mu     sync.Mutex
	run    string
	held   map[string]string
	ready  bool
	// told is closed once Swarm has said what to hold, since this started.
	told  chan struct{}
	isSet bool
	// box is what the file is encrypted with, and locked the same as the chip has it.
	box    []byte
	locked *tpm.Locked
	// chip is whether the last question to it worked.
	chip    bool
	problem string
	tried   time.Time
	// failed is how many times in a row it didn't take them.
	failed int
}

type keysFile struct {
	Locked *tpm.Locked `json:"locked"`
	Sealed []byte      `json:"sealed"`
}

func newKeys(path string, ask func(context.Context, tpm.Question) (tpm.Answer, error)) *Keys {
	return &Keys{path: path, ask: ask, run: settings.RandomString(16), held: map[string]string{}, told: make(chan struct{})}
}

// KeysState is what Swarm is told.
type KeysState struct {
	// Ready is false until the chip has answered after a start.
	Ready bool              `json:"ready"`
	TPM   bool              `json:"tpm"`
	Run   string            `json:"run"`
	Keys  map[string]string `json:"keys"`
}

// Get gives what's held.
func (k *Keys) Get() KeysState {
	k.mu.Lock()
	defer k.mu.Unlock()
	return KeysState{Ready: k.ready, TPM: k.chip, Run: k.run, Keys: maps.Clone(k.held)}
}

// Chip says whether the machine's security chip keeps them too, and if not, why.
func (k *Keys) Chip() (bool, string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.chip, k.problem
}

func closeBox(box, plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(box)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	return gcm.Seal(nonce, nonce, plain, []byte("honeycomb swarm keys")), nil
}

func openBox(box, sealed []byte) ([]byte, error) {
	block, err := aes.NewCipher(box)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(sealed) < gcm.NonceSize() {
		return nil, errors.New("too short")
	}
	return gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], []byte("honeycomb swarm keys"))
}

// Load gets back what was held before Honeycomb stopped, if the chip agrees.
func (k *Keys) Load(ctx context.Context) {
	k.writing.Lock()
	defer k.writing.Unlock()
	defer func() {
		k.mu.Lock()
		k.ready = true
		k.mu.Unlock()
	}()
	data, err := os.ReadFile(k.path)
	if err != nil {
		return
	}
	var file keysFile
	if json.Unmarshal(data, &file) != nil || file.Locked == nil {
		return
	}
	var answer tpm.Answer
	for try := range 3 {
		if answer, err = k.ask(ctx, tpm.Question{Open: file.Locked}); err == nil && answer.Problem != "" {
			err = errors.New(answer.Problem)
		}
		if err == nil || answer.Changed || try == 2 {
			break
		}
		// Right after the machine started, Docker or the chip may need a moment.
		select {
		case <-ctx.Done():
			return
		case <-time.After(loadAgain):
		}
	}
	held := map[string]string{}
	if err == nil {
		var plain []byte
		if len(answer.Secret) != 32 {
			err = errors.New("the chip gave something else")
		} else if plain, err = openBox(answer.Secret, file.Sealed); err == nil {
			err = json.Unmarshal(plain, &held)
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err != nil {
		k.problem = err.Error()
		log.Printf("This machine's security chip didn't give back the keys to people's assistants: %v. Their apps open them instead, and then the chip gets them anew.", err)
		return
	}
	// Swarm may have been quicker.
	for name, key := range k.held {
		held[name] = key
	}
	k.held, k.box, k.locked, k.chip, k.problem = held, answer.Secret, file.Locked, true, ""
	log.Printf("This machine's security chip opened the keys to %d people's assistants", len(held))
}

// loadAgain is how long to leave a chip that didn't answer.
var loadAgain = 5 * time.Second

var keyRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Set replaces what's held.
func (k *Keys) Set(ctx context.Context, keys map[string]string) error {
	if len(keys) > 10_000 {
		return errors.New("that's too many")
	}
	for name, key := range keys {
		if !keyRe.MatchString(name) || len(key) < 32 || len(key) > 200 {
			return errors.New("that isn't a key")
		}
	}
	k.mu.Lock()
	k.held = maps.Clone(keys)
	if !k.isSet {
		k.isSet = true
		close(k.told)
	}
	k.mu.Unlock()
	k.saving.Go(func() { k.save(context.WithoutCancel(ctx)) })
	return nil
}

// save writes what's held, for when the machine was off.
func (k *Keys) save(ctx context.Context) {
	k.writing.Lock()
	defer k.writing.Unlock()
	k.mu.Lock()
	held, box, locked := maps.Clone(k.held), k.box, k.locked
	// A chip that isn't there won't be there in ten seconds either.
	wait := box == nil && !k.tried.IsZero() && time.Since(k.tried) < time.Hour
	k.mu.Unlock()
	if len(held) == 0 {
		// Nobody is in yet, and the chip may give it back at the next start.
		if box == nil {
			return
		}
		if err := os.Remove(k.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("Couldn't delete the keys to people's assistants: %v", err)
		}
		return
	}
	if wait {
		return
	}
	if box == nil {
		box = make([]byte, 32)
		rand.Read(box)
		answer, err := k.ask(ctx, tpm.Question{Lock: box})
		if err == nil && answer.Locked == nil {
			err = errors.New(answer.Problem)
		}
		k.mu.Lock()
		k.tried = time.Now()
		k.chip = err == nil
		if err != nil {
			k.problem = err.Error()
			if k.failed < len(lockAgain) {
				time.AfterFunc(lockAgain[k.failed], func() { k.again(ctx) })
			}
			k.failed++
			k.mu.Unlock()
			log.Printf("Honeycomb can't use a security chip (TPM 2.0) here, so after this machine was off, people's assistants stay locked until one of their apps opens them: %v", err)
			// What's there is out of date.
			os.Remove(k.path)
			return
		}
		locked = answer.Locked
		k.box, k.locked, k.problem, k.failed = box, locked, "", 0
		k.mu.Unlock()
		log.Printf("This machine's security chip now keeps the keys to people's assistants for when it was off")
	}
	plain, _ := json.Marshal(held)
	sealed, err := closeBox(box, plain)
	if err == nil {
		var data []byte
		if data, err = json.Marshal(keysFile{Locked: locked, Sealed: sealed}); err == nil {
			err = settings.WriteFileAtomic(k.path, data, 0o600)
		}
	}
	if err != nil {
		log.Printf("Couldn't save the keys to people's assistants: %v", err)
	}
}

// lockAgain is when to offer the keys again to a chip that didn't take them.
// Swarm only sends them when something changes, and by the next reboot the chip
// has to have them. A machine without a chip isn't asked forever.
var lockAgain = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour}

func (k *Keys) again(ctx context.Context) {
	k.mu.Lock()
	k.tried = time.Time{}
	k.mu.Unlock()
	k.save(ctx)
}

// wait waits for Swarm to say what to hold, before it's stopped. One that was
// running while Honeycomb restarted has the only copy, if there's no chip.
func (k *Keys) wait(ctx context.Context, most time.Duration) {
	select {
	case <-k.told:
	case <-time.After(most):
	case <-ctx.Done():
	}
}

// beforeSwarm makes sure of that, if the Swarm that's running is about to be
// replaced and is one that hands its keys over.
func (m *Manager) beforeSwarm(ctx context.Context, spec docker.ContainerSpec) {
	info, err := m.docker.Inspect(ctx, spec.Name)
	if err != nil || !info.State.Running || info.Config.Labels[docker.SpecLabel] == hashSpec(spec) {
		return
	}
	if slices.ContainsFunc(info.Config.Env, func(v string) bool { return strings.HasPrefix(v, "SWARM_HONEYCOMB_URL=") }) {
		m.Keys.wait(ctx, 30*time.Second)
	}
}

// --- The chip ------------------------------------------------------------------

const tpmService = "tpm"

// askTPM puts a question to this machine's chip. A container that does nothing
// else gets it, for as long as that takes.
func (m *Manager) askTPM(ctx context.Context, q tpm.Question) (tpm.Answer, error) {
	var answer tpm.Answer
	ctx, done := context.WithTimeout(ctx, 2*time.Minute)
	defer done()
	// It's reached by name, which takes being on the same network.
	if err := m.ConnectSelf(ctx); err != nil {
		return answer, err
	}
	self, err := m.docker.Inspect(ctx, m.Self)
	if err != nil || m.Self == "" {
		return answer, errors.New("Honeycomb can't tell which container it runs in")
	}
	name, token := containerName(tpmService), settings.RandomString(40)
	m.docker.Remove(ctx, name) // one that was cut short
	id, err := m.docker.Create(ctx, docker.ContainerSpec{
		Name: name, Image: self.Config.Image, Network: Network, Aliases: []string{name},
		Labels:     map[string]string{docker.ManagedLabel: "true"},
		Entrypoint: []string{"/usr/local/bin/honeycomb"}, Cmd: []string{"tpm"},
		Env:     []string{tpm.TokenEnv + "=" + token},
		Devices: []string{tpm.Device},
		Restart: "no",
		// Some systems give the device to a user of its own.
		Limits: &docker.Limits{CapAdd: []string{"DAC_OVERRIDE"}, ReadOnly: true, Memory: 128 << 20, Pids: 64, LogMB: 1},
	})
	if err != nil {
		return answer, err
	}
	defer func() {
		clean, done := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer done()
		if err := m.docker.Remove(clean, id); err != nil {
			log.Printf("Couldn't remove %s: %v", name, err)
		}
	}()
	if err := m.docker.Start(ctx, id); err != nil {
		return answer, fmt.Errorf("this machine doesn't show a TPM 2.0 at %s: %w", tpm.Device, err)
	}
	body, _ := json.Marshal(q)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+name+":"+tpm.Port+"/", bytes.NewReader(body))
		if err != nil {
			return answer, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := swarmClient.Do(req)
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return answer, fmt.Errorf("the chip's container answered with HTTP %d", resp.StatusCode)
			}
			return answer, json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&answer)
		}
		// Still starting, unless it ended already.
		if info, gone := m.docker.Inspect(ctx, id); gone != nil || (info.State.Status == "exited") {
			said, _ := m.docker.Logs(ctx, id, 3)
			return answer, fmt.Errorf("couldn't open the TPM: %s", stripTimestamps(said))
		}
		select {
		case <-ctx.Done():
			return answer, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}
