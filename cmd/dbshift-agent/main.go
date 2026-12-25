// Command dbshift-agent runs beside a target PostgreSQL server and replaces it
// with a copy of the source when the control plane asks. See docs/agent.md.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/config"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", "agent")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, log)
	stop()
	if err != nil {
		log.Error("exiting", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) (err error) {
	if os.Geteuid() == 0 {
		return errors.New("run the agent as the user that owns the PostgreSQL data directory, not as root")
	}
	values := map[string]string{}
	for _, name := range []string{"DATA_DIR", "STATE_DIR", "CA_FILE", "CERT_FILE", "KEY_FILE"} {
		if values[name], err = config.Required(os.Getenv, "DBSHIFT_AGENT_"+name); err != nil {
			return err
		}
	}
	addr := os.Getenv("DBSHIFT_AGENT_ADDR")
	if addr == "" {
		addr = "127.0.0.1:7443"
	}
	a, err := agent.Open(ctx, agent.Config{
		Log: log, DataDir: values["DATA_DIR"], StateDir: values["STATE_DIR"],
		BinDir: os.Getenv("DBSHIFT_AGENT_BIN_DIR"), Options: os.Getenv("DBSHIFT_AGENT_POSTGRES_OPTIONS"),
	})
	if err != nil {
		return err
	}
	defer func() {
		stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), agent.StopTimeout)
		defer cancel()
		err = errors.Join(err, a.Close(stopping))
	}()
	return a.Serve(ctx, addr, agent.Files{CA: values["CA_FILE"], Cert: values["CERT_FILE"], Key: values["KEY_FILE"]})
}
