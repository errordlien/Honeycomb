package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
)

// A run that may use the internet gets a network of its own with one other
// container on it: a gate (image/internet.py), which lets it through to the
// sites it was allowed and nothing else. There's no route past the gate, so it
// doesn't matter whether the code knows it's there.

const (
	// MaxSites is how many sites a run can be allowed.
	MaxSites = 40
	// MaxSecondsOnline is the longest a run with internet may take. Downloads
	// come out of it.
	MaxSecondsOnline     = 900
	defaultSecondsOnline = 300

	// Providers and modules are big once they're unpacked.
	memoryOnline = 4 << 30
	workMBOnline = 3 << 10

	// onlineAtOnce runs with internet for everyone.
	onlineAtOnce = 2

	gateMemory = 256 << 20
)

var siteRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$`)

// checkSites tidies the sites a job asks for. Names only: an address made of
// numbers says nothing to the person who allowed it.
func (j *Job) checkSites() error {
	if len(j.Sites) > MaxSites {
		return BadRequest(fmt.Sprintf("that's more than %d sites", MaxSites))
	}
	for i, s := range j.Sites {
		s = strings.ToLower(strings.TrimSpace(s))
		if len(s) > 253 || !siteRe.MatchString(s) {
			return BadRequest(fmt.Sprintf("%q isn't a site's name. It should look like registry.terraform.io, without https:// or a path", s))
		}
		j.Sites[i] = s
	}
	slices.Sort(j.Sites)
	j.Sites = slices.Compact(j.Sites)
	return nil
}

// gate is the way out of one run.
type gate struct {
	network, id, ip string
}

func (r *Runner) openGate(ctx context.Context, name string, sites []string) (_ *gate, err error) {
	g := &gate{network: "honeycomb-run-" + name}
	defer func() {
		if err != nil {
			r.closeGate(ctx, g)
		}
	}()
	if err := r.docker.CreateClosedNetwork(ctx, g.network, labels()); err != nil {
		return nil, err
	}
	return g, r.putGate(ctx, g, name, sites)
}

func labels() map[string]string { return map[string]string{docker.ManagedLabel: "true", label: "true"} }

// putGate starts the gate on a run's network.
func (r *Runner) putGate(ctx context.Context, g *gate, name string, sites []string) (err error) {
	allowed, _ := json.Marshal(sites)
	g.id, err = r.docker.Create(ctx, docker.ContainerSpec{
		Name:       "honeycomb-gate-" + name,
		Image:      Image(),
		Entrypoint: []string{"python", "-I", "/opt/internet.py"},
		Env:        []string{"SITES=" + string(allowed)},
		Labels:     labels(),
		Network:    g.network,
		Restart:    "no",
		Limits:     &docker.Limits{ReadOnly: true, Memory: gateMemory, CPUs: 1, Pids: 64, LogMB: 1},
	})
	if err != nil {
		return err
	}
	// Docker's usual network, where none of Honeycomb's services are.
	if err := r.docker.ConnectNetwork(ctx, "bridge", g.id); err != nil {
		return err
	}
	if err := r.docker.Start(ctx, g.id); err != nil {
		return err
	}
	info, err := r.docker.Inspect(ctx, g.id)
	if err != nil {
		return err
	}
	// Given to the run as an address, because gVisor can't use Docker's names.
	if g.ip = info.NetworkSettings.Networks[g.network].IPAddress; g.ip == "" {
		return fmt.Errorf("the way to the internet has no address")
	}
	return nil
}

// refused lists the sites the run tried that it wasn't allowed.
func (r *Runner) refused(ctx context.Context, g *gate) []string {
	out, err := r.docker.Output(ctx, g.id, 1<<20)
	if err != nil {
		log.Printf("Sandbox: couldn't read which sites were refused: %v", err)
	}
	sites := []string{}
	for line := range strings.Lines(string(out)) {
		var site string
		if json.Unmarshal([]byte(line), &site) == nil {
			sites = append(sites, site)
		}
	}
	return sites
}

// closeGate removes the gate and its network, once the run itself is gone.
func (r *Runner) closeGate(ctx context.Context, g *gate) {
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer done()
	if g.id != "" {
		if err := r.docker.Remove(ctx, g.id); err != nil {
			log.Printf("Sandbox: couldn't remove a run's way to the internet: %v", err)
		}
	}
	if err := r.docker.RemoveNetwork(ctx, g.network); err != nil {
		log.Printf("Sandbox: couldn't remove a run's network: %v", err)
	}
}
