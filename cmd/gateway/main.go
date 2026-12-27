// Command gateway is DBShift's data plane. It must not depend on the control
// plane or the metadata database: it keeps the routes it was given in a file.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/saurabhraghuvanshii/dbshift/internal/config"
	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/health"
	"github.com/saurabhraghuvanshii/dbshift/internal/httpserver"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", "gateway")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, log)
	stop()
	if err != nil {
		log.Error("exiting", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	addr, err := config.ListenAddr(os.Getenv, "DBSHIFT_GATEWAY_ADMIN_ADDR", "127.0.0.1:8081")
	if err != nil {
		return err
	}
	token, err := config.Required(os.Getenv, "DBSHIFT_GATEWAY_TOKEN")
	if err != nil {
		return err
	}
	if len(token) < gateway.MinTokenLength {
		return fmt.Errorf("DBSHIFT_GATEWAY_TOKEN must have at least %d characters", gateway.MinTokenLength)
	}
	cfg := gateway.Config{Log: log, StateDir: os.Getenv("DBSHIFT_GATEWAY_STATE_DIR"), ListenHost: os.Getenv("DBSHIFT_GATEWAY_LISTEN_HOST")}
	if !filepath.IsAbs(cfg.StateDir) {
		return errors.New("DBSHIFT_GATEWAY_STATE_DIR must be an absolute path")
	}
	if cfg.ListenHost == "" {
		cfg.ListenHost = "127.0.0.1"
	}
	ip, err := netip.ParseAddr(cfg.ListenHost)
	if err != nil {
		return errors.New("DBSHIFT_GATEWAY_LISTEN_HOST must be an IP address")
	}
	// Passwords and data must not cross a network in the clear.
	cfg.RequireTLS = !ip.IsLoopback()
	ports, err := config.Required(os.Getenv, "DBSHIFT_GATEWAY_PORTS")
	if err != nil {
		return err
	}
	if cfg.Ports, err = gateway.ParsePorts(ports); err != nil {
		return fmt.Errorf("DBSHIFT_GATEWAY_PORTS: %w", err)
	}
	if cfg.Policy, err = destination.Parse(os.Getenv("DBSHIFT_ALLOWED_DESTINATIONS")); err != nil {
		return fmt.Errorf("DBSHIFT_ALLOWED_DESTINATIONS: %w", err)
	}
	cfg.Name = os.Getenv("DBSHIFT_GATEWAY_HOST")
	cfg.PgBouncer = os.Getenv("DBSHIFT_PGBOUNCER")
	cfg.PoolCert, cfg.PoolKey = os.Getenv("DBSHIFT_POOL_CERT_FILE"), os.Getenv("DBSHIFT_POOL_KEY_FILE")
	if (cfg.PoolCert == "") != (cfg.PoolKey == "") {
		return errors.New("DBSHIFT_POOL_CERT_FILE and DBSHIFT_POOL_KEY_FILE belong together")
	}
	for _, name := range []string{"DBSHIFT_PGBOUNCER", "DBSHIFT_POOL_CERT_FILE", "DBSHIFT_POOL_KEY_FILE"} {
		if path := os.Getenv(name); path != "" && !filepath.IsAbs(path) {
			return errors.New(name + " must be an absolute path")
		}
	}
	g, err := gateway.New(cfg)
	if err != nil {
		return err
	}
	workCtx, stop := context.WithCancel(ctx)
	var working sync.WaitGroup
	working.Go(func() { g.Run(workCtx) })
	defer working.Wait()
	defer stop()

	// Not ready while an endpoint cannot carry traffic.
	routes := health.Check{Name: "routes", Run: func(context.Context) error {
		if problem := g.Ready(); problem != "" {
			return &health.Failure{Detail: problem}
		}
		return nil
	}}
	healthHandler := health.Handler("gateway", log, routes)
	mux := http.NewServeMux()
	mux.Handle("/healthz", healthHandler)
	mux.Handle("/readyz", healthHandler)
	mux.Handle("/", g.Handler(token))
	return httpserver.Run(ctx, addr, mux, log)
}
