package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/render"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/yamlx"
)

// What package watch needs: how the containers are doing, and ways to get a
// bridge going again.

// Container describes a service's container.
func (m *Manager) Container(ctx context.Context, svc string) (*docker.ContainerInfo, error) {
	return m.docker.Inspect(ctx, containerName(svc))
}

// Counters reads what a service's container has used so far.
func (m *Manager) Counters(ctx context.Context, svc string) (docker.Counters, error) {
	c, ok := m.docker.(interface {
		Counters(ctx context.Context, id string) (docker.Counters, error)
	})
	if !ok {
		return docker.Counters{}, errors.New("this Docker client doesn't count")
	}
	return c.Counters(ctx, containerName(svc))
}

// ReviveBridge restarts a bridge that stopped working and waits for it. It
// returns false when there was nothing to do by the time it got its turn.
func (m *Manager) ReviveBridge(ctx context.Context, id string, log func(string, ...any)) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	if b, ok := s.Bridge(id); !ok || !b.Enabled {
		log("%s is turned off now", id)
		return false, nil
	}
	up, err := m.BridgeUp(ctx, id)
	if err != nil {
		return false, err
	}
	if up {
		log("%s works again by itself", id)
		return false, nil
	}
	svc := BridgeService(id)
	log("Restarting %s", svc)
	if err := m.docker.Restart(ctx, containerName(svc)); err != nil {
		return true, err
	}
	if err := m.waitHealthy(ctx, containerName(svc), log); err != nil {
		return true, m.withLogs(ctx, svc, err)
	}
	return true, nil
}

// RebuildBridge makes a bridge's container again from scratch: a fresh
// download of the same version, its config written anew from the settings, and
// its access to the database and Synapse put right. The database, the files in
// its folder and the settings stay, so nobody has to sign in again.
func (m *Manager) RebuildBridge(ctx context.Context, id string, log func(string, ...any)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.settings.Get()
	svc := BridgeService(id)
	b, t, err := bridgeOf(svc, s)
	if err != nil {
		return err
	}
	if !b.Enabled {
		return fmt.Errorf("turn %s on first", id)
	}
	if err := m.docker.EnsureNetwork(ctx, Network); err != nil {
		return err
	}
	if err := m.ConnectSelf(ctx); err != nil {
		log("Warning: Honeycomb couldn't join the %s network (%v), so logins from its pages won't reach the bridge", Network, err)
	}

	// The old container goes only when everything for the new one is ready.
	image := bridgeImage(b, t)
	log("Downloading %s again", image)
	if err := m.docker.Pull(ctx, image, nil); err != nil {
		if ok, ierr := m.docker.ImageExists(ctx, image); ierr != nil || !ok {
			return err
		}
		log("That didn't work (%v), so the copy that's here is used", err)
	}
	if _, err := m.bridgeExample(image); err != nil {
		os.Remove(m.examplePath(image))
	}
	if err := m.generateExample(ctx, t, image, log); err != nil {
		return err
	}
	log("Checking %s's database; what's in it stays", id)
	if err := m.psql(ctx, s, bridgeDatabaseSQL(b)); err != nil {
		return err
	}
	cfg, _, err := m.Effective(svc, s)
	if err != nil {
		return err
	}
	if res := m.check(ctx, svc, s, cfg); !res.OK {
		return fmt.Errorf("the bridge config isn't valid: %s", strings.Join(res.Errors, "; "))
	}
	if err := m.repairRegistration(ctx, s, id, log); err != nil {
		return err
	}
	if old, _ := os.ReadFile(m.configPath(svc)); string(old) != string(cfg) {
		log("Writing its config again")
		if _, err := m.saveSnapshot(svc, "Before rebuilding"); err != nil {
			return fmt.Errorf("saving a backup of the current config: %w", err)
		}
	}
	if err := m.writeBridgeFiles(svc, s, cfg); err != nil {
		return err
	}

	m.removeContainer(ctx, svc, log)
	if _, err := m.ensureContainer(ctx, m.bridgeSpec(svc, s, hashBytes(cfg)), log); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, containerName(svc), log); err != nil {
		return m.withLogs(ctx, svc, err)
	}
	log("%s is rebuilt and running", id)
	return nil
}

// repairRegistration makes sure Synapse was told about a bridge the way the
// bridge expects. Synapse only restarts when something was wrong.
func (m *Manager) repairRegistration(ctx context.Context, s settings.Settings, id string, log func(string, ...any)) error {
	regs, err := m.registrations(s)
	if err != nil {
		return err
	}
	name := id + ".yaml"
	onDisk, _ := os.ReadFile(m.paths.local("synapse", render.AppserviceDir, name))
	live, err := os.ReadFile(m.configPath("synapse"))
	if err != nil {
		return err
	}
	tree, err := yamlx.Parse(live)
	if err != nil {
		return fmt.Errorf("reading Synapse's config: %w", err)
	}
	files, _ := tree["app_service_config_files"].([]any)
	listed := slices.ContainsFunc(files, func(f any) bool { p, _ := f.(string); return filepath.Base(p) == name })
	if listed && string(onDisk) == string(regs[name]) {
		return nil
	}
	log("Synapse's registration of %s was wrong; putting it right", id)
	if !listed {
		cfg, _, err := m.Effective("synapse", s)
		if err != nil {
			return err
		}
		return m.apply(ctx, "synapse", s, nil, cfg, "Bridge "+id+" rebuilt", log)
	}
	if err := m.writeRegistrations(s); err != nil {
		return err
	}
	if err := m.docker.Restart(ctx, containerName("synapse")); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, containerName("synapse"), log); err != nil {
		return m.withLogs(ctx, "synapse", err)
	}
	return nil
}
