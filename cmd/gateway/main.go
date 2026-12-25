// Command gateway is DBShift's data plane. It must not depend on the control
// plane or the metadata database. Routing arrives in Phase 08; for now it only
// reports health.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/saurabhraghuvanshii/dbshift/internal/config"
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
	// Never ready without a route: the gateway must not claim it can carry traffic.
	routes := health.Check{Name: "routes", Run: func(context.Context) error {
		return &health.Failure{Detail: "no routes; routing is not implemented yet"}
	}}
	return httpserver.Run(ctx, addr, health.Handler("gateway", log, routes), log)
}
