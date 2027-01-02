package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/tpm"
)

// fakeChip keeps what it's given under a number.
type fakeChip struct {
	secrets [][]byte
	asked   int
	problem string
	changed bool
	// busy is how many more times it takes nothing.
	busy int
}

func (c *fakeChip) ask(_ context.Context, q tpm.Question) (tpm.Answer, error) {
	c.asked++
	if c.problem != "" {
		return tpm.Answer{Problem: c.problem, Changed: c.changed}, nil
	}
	if q.Open != nil {
		return tpm.Answer{Secret: c.secrets[q.Open.Bits]}, nil
	}
	if c.busy > 0 {
		c.busy--
		return tpm.Answer{Problem: "busy"}, nil
	}
	c.secrets = append(c.secrets, bytes.Clone(q.Lock))
	return tpm.Answer{Locked: &tpm.Locked{Bits: len(c.secrets) - 1}}, nil
}

// put is Set, once it's on the disk.
func put(t *testing.T, k *Keys, keys map[string]string) {
	t.Helper()
	if err := k.Set(t.Context(), keys); err != nil {
		t.Fatal(err)
	}
	k.saving.Wait()
}

func TestKeys(t *testing.T) {
	usual := loadAgain
	loadAgain = time.Millisecond
	defer func() { loadAgain = usual }()
	path := filepath.Join(t.TempDir(), "swarm-keys.json")
	ann, bea := strings.Repeat("a", 64), strings.Repeat("b", 64)
	secret := strings.Repeat("s3cret-", 6)
	chip := &fakeChip{}

	k := newKeys(path, chip.ask)
	if k.Get().Ready {
		t.Error("ready before looking")
	}
	k.Load(t.Context())
	if st := k.Get(); !st.Ready || chip.asked != 0 || len(st.Keys) != 0 {
		t.Error("asked the chip for nothing:", st, chip.asked)
	}
	for _, bad := range []map[string]string{{"@ann:x": secret}, {ann: "short"}, {ann: strings.Repeat("x", 201)}} {
		if k.Set(t.Context(), bad) == nil {
			t.Error("took", bad)
		}
	}
	put(t, k, map[string]string{ann: secret})
	put(t, k, map[string]string{ann: secret, bea: secret + "b"})
	if on, problem := k.Chip(); !on || problem != "" || len(chip.secrets) != 1 {
		t.Error(on, problem, len(chip.secrets))
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte("s3cret")) || bytes.Contains(data, []byte(ann)) {
		t.Fatal("readable on the disk:", err, string(data))
	}

	// After the machine was off.
	again := newKeys(path, chip.ask)
	again.Load(t.Context())
	if st := again.Get(); !st.Ready || !st.TPM || st.Run == k.Get().Run || st.Keys[ann] != secret || st.Keys[bea] != secret+"b" {
		t.Error(st)
	}

	// A chip that's busy is asked again, and one that can't now doesn't cost the file.
	chip.asked, chip.problem = 0, "busy"
	busy := newKeys(path, chip.ask)
	busy.Load(t.Context())
	busy.Set(t.Context(), map[string]string{})
	busy.saving.Wait()
	if st := busy.Get(); !st.Ready || len(st.Keys) != 0 || chip.asked != 3 {
		t.Error(st, chip.asked)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("gave up on what's there:", err)
	}

	// New firmware: the apps open theirs, and the chip gets them anew.
	chip.asked, chip.changed = 0, true
	updated := newKeys(path, chip.ask)
	updated.Load(t.Context())
	if chip.asked != 1 {
		t.Error("asked", chip.asked, "times")
	}
	chip.problem = ""
	put(t, updated, map[string]string{ann: secret})
	last := newKeys(path, chip.ask)
	last.Load(t.Context())
	if st := last.Get(); len(st.Keys) != 1 || st.Keys[ann] != secret || len(chip.secrets) != 2 {
		t.Error(st)
	}
	put(t, last, nil)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Error("the last one's key is still there:", err)
	}
}

// After new firmware the chip refuses. Each person's app opens theirs, and from
// then on the chip has it again, also if it was busy just then.
func TestKeysAfterNewFirmware(t *testing.T) {
	usual, later := loadAgain, lockAgain
	loadAgain, lockAgain = time.Millisecond, []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { loadAgain, lockAgain = usual, later }()
	path := filepath.Join(t.TempDir(), "swarm-keys.json")
	ann, bea := strings.Repeat("a", 64), strings.Repeat("b", 64)
	old, fresh := strings.Repeat("old-", 10), strings.Repeat("new-", 10)
	chip := &fakeChip{}
	put(t, newKeys(path, chip.ask), map[string]string{ann: old, bea: old})

	before, _ := os.ReadFile(path)
	chip.problem, chip.changed = "changed", true
	k := newKeys(path, chip.ask)
	k.Load(t.Context())
	put(t, k, nil) // nobody is in yet
	chip.problem, chip.changed, chip.busy = "", false, 2
	put(t, k, map[string]string{ann: fresh})
	for range 2000 {
		// On the disk, and not the old one.
		if data, err := os.ReadFile(path); err == nil && !bytes.Equal(data, before) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	for _, want := range []map[string]string{{ann: fresh}, {ann: fresh, bea: fresh}} {
		put(t, k, want)
		next := newKeys(path, chip.ask)
		next.Load(t.Context())
		if st := next.Get(); !st.TPM || !maps.Equal(st.Keys, want) {
			t.Error("after the next reboot:", st, "instead of", want)
		}
	}
	if len(chip.secrets) != 2 {
		t.Error("locked", len(chip.secrets), "times")
	}
}

func TestKeysWithoutAChip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "swarm-keys.json")
	chip := &fakeChip{problem: "there's none"}
	k := newKeys(path, chip.ask)
	k.Load(t.Context())
	name, key := strings.Repeat("a", 64), strings.Repeat("s", 40)
	put(t, k, map[string]string{name: key})
	put(t, k, map[string]string{name: key + "x"})
	if on, problem := k.Chip(); on || problem != "there's none" || chip.asked != 1 {
		t.Error(on, problem, chip.asked)
	}
	if st := k.Get(); st.Keys[name] != key+"x" || st.TPM {
		t.Error("not held while it runs:", st)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("written down with nothing to protect it")
	}
}

// running has a Swarm with these variables.
type running struct {
	inspectOnly
	env []string
}

func (r running) Inspect(context.Context, string) (*docker.ContainerInfo, error) {
	info := &docker.ContainerInfo{}
	info.State.Running, info.Config.Env = true, r.env
	return info, nil
}

func TestSwarmIsntStoppedWithTheOnlyCopy(t *testing.T) {
	m := swarmOn(t)
	spec := docker.ContainerSpec{Name: "honeycomb-swarm"}
	begin := time.Now()
	m.docker = running{env: []string{"A=b"}}
	m.beforeSwarm(t.Context(), spec) // an older one has nothing to say
	m.docker = running{env: []string{"SWARM_HONEYCOMB_URL=http://honeycomb:8080"}}
	go func() {
		time.Sleep(50 * time.Millisecond)
		m.Keys.Set(context.Background(), map[string]string{})
	}()
	m.beforeSwarm(t.Context(), spec)
	if took := time.Since(begin); took < 50*time.Millisecond || took > 10*time.Second {
		t.Error("waited", took)
	}
}

func TestSwarmLink(t *testing.T) {
	m := swarmOn(t)
	var got map[string]string
	old := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if old {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"locked":false,"id":"x"}`))
	}))
	defer srv.Close()
	usual := swarmURL
	swarmURL = srv.URL
	defer func() { swarmURL = usual }()
	out, err := m.SwarmLink(t.Context(), "@a:example.com", SwarmApp{ID: "i", Name: "GAME", Open: "o"})
	if err != nil || string(out) != `{"locked":false,"id":"x"}` || len(got) != 4 || got["user"] != "@a:example.com" || got["open"] != "o" {
		t.Error(string(out), err, got)
	}
	old = true
	if _, err := m.SwarmLink(t.Context(), "@a:example.com", SwarmApp{}); !errors.Is(err, ErrOldSwarm) {
		t.Error(err)
	}
}
