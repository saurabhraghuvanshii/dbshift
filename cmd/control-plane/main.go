// Command control-plane serves the DBShift API and manages its metadata schema.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/api"
	"github.com/saurabhraghuvanshii/dbshift/internal/buildinfo"
	"github.com/saurabhraghuvanshii/dbshift/internal/config"
	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/health"
	"github.com/saurabhraghuvanshii/dbshift/internal/httpserver"
	"github.com/saurabhraghuvanshii/dbshift/internal/live"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/pgtools"
	"github.com/saurabhraghuvanshii/dbshift/internal/routing"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
	"github.com/saurabhraghuvanshii/dbshift/internal/telemetry"
	"github.com/saurabhraghuvanshii/dbshift/internal/worker"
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

// serve starts even when the metadata database or the identity provider is
// down. /readyz reports on the database until it is fixed.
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
	box, err := secret.NewBox(os.Getenv("DBSHIFT_SECRET_KEY"))
	if err != nil {
		return err
	}
	apiConfig, err := loadAPIConfig(os.Getenv)
	if err != nil {
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("metadata pool: %w", err)
	}
	defer pool.Close()

	store := metadata.NewStore(pool, box)
	apiConfig.Log, apiConfig.Store, apiConfig.Stopping = log, store, ctx.Done()
	client, ports, err := loadGateway(os.Getenv)
	if err != nil {
		return err
	}
	if client != nil {
		apiConfig.Routes, apiConfig.Ports = routing.New(log, store, client), ports
	}
	apiHandler, err := api.Handler(apiConfig)
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	healthHandler := health.Handler("control-plane", log, metadata.Check(pool, len(migrations)))
	mux := http.NewServeMux()
	mux.Handle("/healthz", healthHandler)
	mux.Handle("/readyz", healthHandler)
	mux.Handle("/", apiHandler)

	// The workers stop with the server, whether it is told to or fails.
	scanner := scan.Scanner{Store: store, Policy: apiConfig.Policy, Agents: apiConfig.Agents, Tools: apiConfig.Tools, GatewayHost: apiConfig.GatewayHost}
	workCtx, stopWork := context.WithCancel(ctx)
	var working sync.WaitGroup
	working.Go(func() {
		worker.New(worker.Config{
			Log: log, Store: store,
			Steps: live.Steps(scanner), Cleanup: live.Cleanup(scanner),
		}).Run(workCtx)
	})
	working.Go(func() { telemetry.New(telemetry.Config{Log: log, Scanner: scanner, Gateway: client}).Run(workCtx) })
	if apiConfig.Routes != nil {
		working.Go(func() { apiConfig.Routes.Run(workCtx) })
	}
	defer working.Wait()
	defer stopWork()
	return httpserver.Run(ctx, addr, mux, log)
}

// loadGateway returns nil if this install has no gateway.
func loadGateway(get config.Lookup) (*gateway.Client, gateway.Ports, error) {
	if get("DBSHIFT_GATEWAY_ADMIN_URL") == "" {
		return nil, gateway.Ports{}, nil
	}
	address, err := config.WebURL(get, "DBSHIFT_GATEWAY_ADMIN_URL")
	if err != nil {
		return nil, gateway.Ports{}, err
	}
	token, err := config.Required(get, "DBSHIFT_GATEWAY_TOKEN")
	if err != nil {
		return nil, gateway.Ports{}, err
	}
	text, err := config.Required(get, "DBSHIFT_GATEWAY_PORTS")
	if err != nil {
		return nil, gateway.Ports{}, err
	}
	ports, err := gateway.ParsePorts(text)
	if err != nil {
		return nil, gateway.Ports{}, fmt.Errorf("DBSHIFT_GATEWAY_PORTS: %w", err)
	}
	return &gateway.Client{URL: address, Token: token}, ports, nil
}

func loadAPIConfig(get config.Lookup) (api.Config, error) {
	var cfg api.Config
	issuer, err := config.WebURL(get, "DBSHIFT_OIDC_ISSUER")
	if err != nil {
		return cfg, err
	}
	if cfg.PublicURL, err = config.WebURL(get, "DBSHIFT_PUBLIC_URL"); err != nil {
		return cfg, err
	}
	if cfg.OIDC.ClientID, err = config.Required(get, "DBSHIFT_OIDC_CLIENT_ID"); err != nil {
		return cfg, err
	}
	cfg.OIDC.Issuer = issuer.String()
	cfg.OIDC.ClientSecret = secret.Value(get("DBSHIFT_OIDC_CLIENT_SECRET"))
	cfg.OIDC.FirstAdminSubject = get("DBSHIFT_FIRST_ADMIN_SUBJECT")
	cfg.Policy, err = destination.Parse(get("DBSHIFT_ALLOWED_DESTINATIONS"))
	if err != nil {
		return cfg, fmt.Errorf("DBSHIFT_ALLOWED_DESTINATIONS: %w", err)
	}
	// Read when an agent is contacted, so an install without agents needs none.
	cfg.Agents = &agent.Client{Policy: cfg.Policy, Files: agent.Files{
		CA: get("DBSHIFT_AGENT_CA_FILE"), Cert: get("DBSHIFT_AGENT_CLIENT_CERT_FILE"), Key: get("DBSHIFT_AGENT_CLIENT_KEY_FILE"),
	}}
	cfg.GatewayHost = get("DBSHIFT_GATEWAY_HOST")
	cfg.Tools = pgtools.Tools{Policy: cfg.Policy, Dirs: filepath.SplitList(get("DBSHIFT_PG_BIN_DIRS"))}
	return cfg, nil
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
