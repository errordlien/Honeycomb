// Command honeycomb is the Honeycomb controller: it serves the web UI and
// runs the Matrix services as sibling Docker containers.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/errordlien/honeycomb/internal/api"
	"github.com/errordlien/honeycomb/internal/auth"
	"github.com/errordlien/honeycomb/internal/docker"
	"github.com/errordlien/honeycomb/internal/jobs"
	"github.com/errordlien/honeycomb/internal/settings"
	"github.com/errordlien/honeycomb/internal/stack"
	"github.com/errordlien/honeycomb/web"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	dataDir := env("HONEYCOMB_DATA_DIR", "/data")
	hostDir := os.Getenv("HONEYCOMB_HOST_DATA_DIR")
	listen := env("HONEYCOMB_LISTEN", ":8080")
	if hostDir == "" {
		return errors.New("HONEYCOMB_HOST_DATA_DIR must be set to the host path mounted at " + dataDir +
			" (for example /mnt/user/appdata/honeycomb), because Honeycomb's services are started by the host's Docker")
	}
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
	mgr := stack.New(dc, store, stack.Paths{Local: dataDir, Host: hostDir})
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

	go func() {
		if err := mgr.Reconcile(ctx, func(f string, args ...any) { log.Printf(f, args...) }); err != nil {
			log.Printf("Startup check of services failed: %v", err)
		}
	}()

	srv := &http.Server{
		Addr: listen,
		Handler: (&api.Server{
			Auth:     a,
			Settings: store,
			Stack:    mgr,
			Jobs:     jobs.NewRunner(),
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
	log.Printf("Honeycomb %s listening on %s", api.Version, listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("web server: %w", err)
	}
	return nil
}

// selfContainer is Honeycomb's own container ID or name: HONEYCOMB_CONTAINER
// if set, otherwise the hostname Docker gives a container (its short ID).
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
