// Command honeycomb is the Honeycomb controller: it serves the web UI and
// runs the Matrix services as sibling Docker containers.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // scheduled backups use the TZ variable's local time

	"github.com/errordlien/honeycomb/internal/ai"
	"github.com/errordlien/honeycomb/internal/alerts"
	"github.com/errordlien/honeycomb/internal/api"
	"github.com/errordlien/honeycomb/internal/audit"
	"github.com/errordlien/honeycomb/internal/auth"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/jobs"
	"github.com/errordlien/honeycomb/internal/seal"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
	"github.com/errordlien/honeycomb/internal/tpm"
	"github.com/errordlien/honeycomb/internal/vault"
	"github.com/errordlien/honeycomb/internal/watch"
	"github.com/errordlien/honeycomb/web"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	// Backups run this binary in their own containers to encrypt files.
	if len(os.Args) > 1 && (os.Args[1] == "seal" || os.Args[1] == "open") {
		if err := seal.Main(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "honeycomb: error:", err)
			os.Exit(1)
		}
		return
	}
	// The only thing that gets this machine's security chip, for a moment.
	if len(os.Args) > 1 && os.Args[1] == "tpm" {
		if err := tpm.Main(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	dataDir := env("HONEYCOMB_DATA_DIR", "/data")
	hostDir := os.Getenv("HONEYCOMB_HOST_DATA_DIR")
	listen := env("HONEYCOMB_LISTEN", ":8080")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return err
	}

	store, err := settings.Open(dataDir)
	if err != nil {
		return err
	}
	dc, err := docker.New()
	if err != nil {
		return err
	}
	if hostDir == "" {
		// Ask Docker which host folder is mounted at the data folder, so
		// the Unraid template needs the path only once.
		hostDir = findHostDir(dc, dataDir)
	}
	if hostDir == "" {
		return errors.New("HONEYCOMB_HOST_DATA_DIR must be set to the host path mounted at " + dataDir +
			" (for example /mnt/user/appdata/honeycomb), because Honeycomb's services are started by the host's Docker")
	}
	mgr := stack.New(dc, store, stack.Paths{Local: dataDir, Host: hostDir})
	limit, err := strconv.ParseInt(env("HONEYCOMB_APP_STORAGE_MB", "2048"), 10, 64)
	if err != nil || limit < 0 {
		return errors.New("HONEYCOMB_APP_STORAGE_MB must be a number of megabytes, or 0 to keep nothing for apps")
	}
	files := vault.New(filepath.Join(dataDir, "store"), limit<<20)
	mgr.AppFiles = files
	stack.Version = api.Version
	trail := audit.New(filepath.Join(dataDir, "audit.jsonl"))
	runner := jobs.NewRunner()
	runner.Done = api.AuditJob(trail)
	a := auth.New(store, dataDir)

	if !a.HasAdmin() {
		tok, err := a.SetupToken()
		if err != nil {
			return err
		}
		log.Printf("Setup token: %s", tok)
		log.Printf("Open the Honeycomb web UI and enter this token to create the admin password.")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	if err := dc.Ping(pingCtx); err != nil {
		log.Printf("Warning: can't reach Docker (%v). Check the socket proxy or the /var/run/docker.sock mount.", err)
	}
	cancel()

	// Join the services' network so the bridges' login APIs are reachable by
	// container name. This happens before listening: attaching a network
	// re-plumbs the container's published port, which briefly drops
	// connections.
	// The socket proxy may still be starting, so keep trying for a while.
	mgr.Self = selfContainer()
	if mgr.Self != "" {
		var err error
		for deadline := time.Now().Add(30 * time.Second); ; {
			netCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = mgr.ConnectSelf(netCtx)
			cancel()
			if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			time.Sleep(time.Second)
		}
		if err != nil {
			log.Printf("Warning: couldn't join the %s network yet (%v). Honeycomb tries again when you add a bridge.", stack.Network, err)
		}
	}

	go mgr.Keys.Load(ctx)
	go func() {
		if err := mgr.Reconcile(ctx, func(f string, args ...any) { log.Printf(f, args...) }); err != nil {
			log.Printf("Startup check of services failed: %v", err)
		}
	}()

	go scheduleJobs(ctx, store, mgr, runner)
	go checkVersions(ctx, mgr)

	ai.Version = api.Version
	assistants, err := ai.New(store, mgr, filepath.Join(dataDir, "ai"), a.Sign)
	if err != nil {
		return err
	}
	assistants.Audit = trail
	aiDone := make(chan struct{})
	go func() { assistants.Run(ctx); close(aiDone) }()
	defer func() { stop(); <-aiDone }()

	monitor, err := alerts.New(store, mgr, filepath.Join(dataDir, "alerts.json"), api.BridgeLogins)
	if err != nil {
		return err
	}
	go monitor.Run(ctx)
	watcher, err := watch.New(store, mgr, runner, filepath.Join(dataDir, "recovery.json"), monitor.Send)
	if err != nil {
		return err
	}
	go watcher.Run(ctx)

	srv := &http.Server{
		Handler: (&api.Server{
			Auth:     a,
			Settings: store,
			Stack:    mgr,
			Jobs:     runner,
			AI:       assistants,
			Alerts:   monitor,
			Watch:    watcher,
			Audit:    trail,
			Vault:    files,
			UI:       web.FS(),
		}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	// What people's browsers have is only in memory until they end.
	defer func() {
		ending, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		mgr.Browser.StopAll(ending)
	}()
	log.Printf("Honeycomb %s listening on %s", api.Version, listen)
	door, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("web server: %w", err)
	}
	// People's browsers share a network with Honeycomb, and have no business here.
	if err := srv.Serve(mgr.Browser.Guard(door)); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("web server: %w", err)
	}
	return nil
}

// selfContainer is Honeycomb's own container ID or name: HONEYCOMB_CONTAINER
// if set, otherwise the hostname Docker gives a container (its short ID).
// findHostDir looks up the host folder behind dataDir in this container's
// own mounts. Docker may still be starting, so it tries for a while.
func findHostDir(dc *docker.Client, dataDir string) string {
	self := selfContainer()
	if self == "" {
		return ""
	}
	for i := 0; i < 15; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		info, err := dc.Inspect(ctx, self)
		cancel()
		if err == nil {
			for _, mt := range info.Mounts {
				if mt.Destination == dataDir {
					log.Printf("Data folder %s is %s on the host", dataDir, mt.Source)
					return mt.Source
				}
			}
			return ""
		}
		time.Sleep(2 * time.Second)
	}
	return ""
}

func selfContainer() string {
	if c := os.Getenv("HONEYCOMB_CONTAINER"); c != "" {
		return c
	}
	if _, err := os.Stat("/.dockerenv"); err != nil {
		return "" // not running in Docker
	}
	h, _ := os.Hostname()
	return h
}

// checkVersions keeps the list of bridge versions fresh for the UI.
func checkVersions(ctx context.Context, mgr *stack.Manager) {
	if !stack.UpdateChecks() {
		return
	}
	for {
		wait := 6 * time.Hour
		if err := mgr.CheckVersions(ctx); err != nil && ctx.Err() == nil {
			log.Printf("Bridge versions: %v", err)
			wait = time.Hour
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// scheduleJobs starts the scheduled backup and the bridges' updates when
// they're due, as jobs the UI can follow. A busy moment (another job running)
// is retried a minute later.
func scheduleJobs(ctx context.Context, store *settings.Store, mgr *stack.Manager, runner *jobs.Runner) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s := store.Get()
		if !s.SetupComplete {
			continue
		}
		if stack.BackupDue(s.Backup, time.Now()) {
			runner.Start("Scheduled backup", func(ctx context.Context, log func(string, ...any)) error {
				_, err := mgr.Backup(ctx, "scheduled", true, log)
				return err
			})
			continue
		}
		if _, busy := runner.Active(); busy || !stack.AutoUpdateDue(s, time.Now()) {
			continue
		}
		if err := mgr.CheckVersions(ctx); err != nil {
			log.Printf("Bridge versions: %v", err) // go on with what's known
		}
		if len(mgr.AutoUpdates()) > 0 {
			if _, err := runner.Start("Update bridges", mgr.AutoUpdate); err != nil {
				continue
			}
		}
		if err := mgr.AutoUpdateChecked(); err != nil {
			log.Printf("Saving the time of the bridge update check: %v", err)
		}
	}
}
