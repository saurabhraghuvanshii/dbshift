// Command control-plane serves the DBShift API and manages its metadata schema.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/dbshift/internal/buildinfo"
	"github.com/saurabhraghuvanshii/dbshift/internal/config"
	"github.com/saurabhraghuvanshii/dbshift/internal/health"
	"github.com/saurabhraghuvanshii/dbshift/internal/httpserver"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
)

const usage = "usage: control-plane <serve|migrate|version>"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", "control-plane")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], log)
	stop()
	if err != nil {
		log.Error("exiting", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, log *slog.Logger) error {
	if len(args) != 1 {
		return fmt.Errorf("%s", usage)
	}
	switch args[0] {
	case "serve":
		return serve(ctx, log)
	case "migrate":
		return migrate(ctx, log)
	case "version":
		fmt.Println(buildinfo.Version)
		return nil
	default:
		return fmt.Errorf("unknown command %q; %s", args[0], usage)
	}
}

// serve starts even when the metadata database is down or not migrated;
// /readyz reports that until it is fixed.
func serve(ctx context.Context, log *slog.Logger) error {
	addr, err := config.ListenAddr(os.Getenv, "DBSHIFT_CONTROL_PLANE_ADDR", "127.0.0.1:8080")
	if err != nil {
		return err
	}
	poolConfig, err := metadata.PoolConfig(os.Getenv("DBSHIFT_METADATA_URL"))
	if err != nil {
		return err
	}
	migrations, err := metadata.Migrations()
	if err != nil {
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("metadata pool: %w", err)
	}
	defer pool.Close()
	return httpserver.Run(ctx, addr, health.Handler("control-plane", log, metadata.Check(pool, len(migrations))), log)
}

func migrate(ctx context.Context, log *slog.Logger) error {
	poolConfig, err := metadata.PoolConfig(os.Getenv("DBSHIFT_METADATA_URL"))
	if err != nil {
		return err
	}
	migrations, err := metadata.Migrations()
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, poolConfig.ConnConfig)
	if err != nil {
		return fmt.Errorf("connect to metadata database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	applied, err := metadata.Migrate(ctx, conn, migrations)
	if err != nil {
		return err
	}
	var installation string
	if err := conn.QueryRow(ctx, "SELECT id::text FROM dbshift.installation").Scan(&installation); err != nil {
		return fmt.Errorf("read installation: %w", err)
	}
	log.Info("metadata schema is current", "applied", applied, "version", len(migrations), "installation", installation)
	return nil
}
