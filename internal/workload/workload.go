// Package workload writes to a lab database and later proves whether every
// acknowledged write is still there (decision D5).
//
// It keeps its own record, the ledger, outside the databases it tests. Each
// operation is one transaction that inserts a row and changes a balance, so
// that both lost rows and lost updates show.
package workload

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Database is the only database the generator ever writes to. It creates it.
const Database = "dbshift_workload"

const accounts = 20

// Operation is one transaction. Its content follows from the seed, the writer
// and the sequence number alone.
type Operation struct {
	ID      string
	Account int
	Amount  int64
	Payload string
}

// Generate returns a writer's nth operation.
func Generate(seed uint64, writer, n int) Operation {
	id := fmt.Sprintf("%d-%d-%d", seed, writer, n)
	sum := sha256.Sum256([]byte(id))
	random := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
	return Operation{
		ID: id, Account: random.IntN(accounts), Amount: random.Int64N(2001) - 1000,
		Payload: strings.Repeat(hex.EncodeToString(sum[:]), 1+random.IntN(8)),
	}
}

// Connect opens a lab database. Only servers on this machine are accepted.
func Connect(ctx context.Context, url, database string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, errors.New("the database URL is not valid") // the parser may quote the password
	}
	// Hosts given as fallbacks would escape the check.
	for _, fallback := range cfg.Fallbacks {
		if fallback.Host != cfg.Host {
			return nil, errors.New("give one host only")
		}
	}
	if ip, err := netip.ParseAddr(cfg.Host); err != nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("%s is not a loopback address; the workload is for the local lab only", cfg.Host)
	}
	if database != "" {
		cfg.Database = database
	}
	cfg.ConnectTimeout = 5 * time.Second
	cfg.RuntimeParams["application_name"] = "dbshift-workload"
	return pgx.ConnectConfig(ctx, cfg)
}

// Prepare creates the workload's database and tables if they are missing.
func Prepare(ctx context.Context, url string) error {
	conn, err := Connect(ctx, url, "")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var found bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_database WHERE datname = $1)", Database).Scan(&found); err != nil {
		return err
	}
	if !found {
		if _, err := conn.Exec(ctx, "CREATE DATABASE "+Database); err != nil {
			return err
		}
	}
	own, err := Connect(ctx, url, Database)
	if err != nil {
		return err
	}
	defer func() { _ = own.Close(context.WithoutCancel(ctx)) }()
	_, err = own.Exec(ctx, fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS operations (
			id text PRIMARY KEY, account int NOT NULL, amount bigint NOT NULL, payload text NOT NULL,
			written_at timestamptz NOT NULL DEFAULT now());
		CREATE TABLE IF NOT EXISTS accounts (id int PRIMARY KEY, balance bigint NOT NULL);
		INSERT INTO accounts SELECT n, 0 FROM generate_series(0, %d) n ON CONFLICT DO NOTHING`, accounts-1))
	return err
}

// Options configure a run of the generator.
type Options struct {
	URL     string
	Seed    uint64
	Writers int
	// Operations is the number per writer. Zero means until ctx ends.
	Operations int
	// Pause between a writer's operations.
	Pause time.Duration
}

// Run writes until it is done or ctx ends. Losing the connection is part of
// the job: the outcome of that operation becomes unknown, and is never retried.
func Run(ctx context.Context, o Options, ledger *Ledger) error {
	if err := Prepare(ctx, o.URL); err != nil {
		return err
	}
	var wg sync.WaitGroup
	errs := make([]error, o.Writers)
	for writer := range o.Writers {
		wg.Go(func() { errs[writer] = write(ctx, o, writer, ledger) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func write(ctx context.Context, o Options, writer int, ledger *Ledger) error {
	var conn *pgx.Conn
	defer func() {
		if conn != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
		}
	}()
	for n := 0; (o.Operations == 0 || n < o.Operations) && ctx.Err() == nil; n++ {
		for conn == nil || conn.IsClosed() {
			var err error
			if conn, err = Connect(ctx, o.URL, Database); err != nil {
				conn = nil
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(200 * time.Millisecond):
				}
			}
		}
		op := Generate(o.Seed, writer, n)
		if err := ledger.Intend(op.ID); err != nil {
			return err
		}
		// An operation that has begun is finished even if ctx ends, so that
		// stopping the generator does not create unknown outcomes.
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		outcome := Apply(opCtx, conn, op)
		cancel()
		if err := ledger.Record(op.ID, outcome); err != nil {
			return err
		}
		if o.Pause > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(o.Pause):
			}
		}
	}
	return nil
}

// Outcome is what the writer knows about an operation.
type Outcome string

// The outcomes. Unknown means the connection failed while the commit was on
// its way: the write may or may not exist, and both are correct.
const (
	Acknowledged Outcome = "acknowledged"
	Rejected     Outcome = "rejected"
	Unknown      Outcome = "unknown"
)

// Apply runs one operation and says what is known about it.
func Apply(ctx context.Context, conn *pgx.Conn, op Operation) Outcome {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return Rejected
	}
	_, err = tx.Exec(ctx, "INSERT INTO operations (id, account, amount, payload) VALUES ($1, $2, $3, $4)", op.ID, op.Account, op.Amount, op.Payload)
	if err == nil {
		_, err = tx.Exec(ctx, "UPDATE accounts SET balance = balance + $2 WHERE id = $1", op.Account, op.Amount)
	}
	if err != nil {
		// COMMIT was never sent, so the server cannot have committed.
		_ = tx.Rollback(ctx)
		return Rejected
	}
	return classify(tx.Commit(ctx))
}

// classify judges the answer to a COMMIT.
func classify(err error) Outcome {
	var answer *pgconn.PgError
	switch {
	case err == nil:
		return Acknowledged
	case errors.Is(err, pgx.ErrTxCommitRollback):
		return Rejected
	// An ordinary error means the transaction was rolled back. FATAL and
	// PANIC end the connection and may come after the commit was written.
	case errors.As(err, &answer) && answer.Severity == "ERROR":
		return Rejected
	}
	return Unknown
}
