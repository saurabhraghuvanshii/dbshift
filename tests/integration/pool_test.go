//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/workload"
)

const lookupPassword = `look "up" 'it`

// setUpPool prepares the workload's database on the source the way
// docs/pooling.md says, with a role for an application.
func setUpPool(t *testing.T) {
	t.Helper()
	admin := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	exec1(t, admin, "CREATE ROLE shop LOGIN PASSWORD 'shop'")
	exec1(t, admin, "CREATE DATABASE "+workload.Database+" OWNER shop")
	t.Cleanup(func() {
		conn := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
		for _, sql := range []string{"DROP DATABASE IF EXISTS " + workload.Database + " WITH (FORCE)", "DROP ROLE IF EXISTS shop", "DROP ROLE IF EXISTS dbshift_pool"} {
			exec1Background(t, conn, sql)
		}
	})
	cmd := exec.CommandContext(t.Context(), "psql", "--no-psqlrc", "--quiet", "-v", "ON_ERROR_STOP=1", "-f", "../../deploy/pgbouncer/setup.sql",
		inDatabase(t, "DBSHIFT_TEST_SOURCE", "postgres", workload.Database))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup.sql: %v\n%s", err, out)
	}
	exec1(t, admin, "ALTER ROLE dbshift_pool PASSWORD '"+strings.ReplaceAll(lookupPassword, "'", "''")+"'")
}

// pooled adds an endpoint with a pool on the port after it, and returns the
// endpoint's path.
func (g *gate) pooled(mode string, changes map[string]any) string {
	g.t.Helper()
	setUpPool(g.t)
	made := g.expect(201, "", "POST", "/v1/endpoints", g.request(g.source(), g.ports.Low, map[string]any{"database": workload.Database}))
	path := "/v1/endpoints/" + made["id"].(string)
	if got := g.limit(200, "", path, 1, mode, changes); got["acked_at"] == nil || got["problem"] != "" {
		g.t.Fatalf("the pool was not confirmed: %v", got)
	}
	return path
}

func (g *gate) limit(status int, code, path string, epoch int, mode string, changes map[string]any) map[string]any {
	g.t.Helper()
	pool := map[string]any{"port": g.ports.Low + 1, "mode": mode, "size": 3, "max_clients": 50, "wait_seconds": 20, "user": "dbshift_pool", "password": lookupPassword}
	for key, value := range changes {
		pool[key] = value
	}
	// The API limits how often anyone can make it sign in somewhere.
	for {
		got, body := g.do("PUT", path+"/settings", map[string]any{"epoch": epoch, "reason": "test", "max_connections": 0, "pool": pool})
		if got == 429 {
			time.Sleep(time.Second)
			continue
		}
		gotCode := ""
		if e, ok := body["error"].(map[string]any); ok {
			gotCode, _ = e["code"].(string)
		}
		if got != status || gotCode != code {
			g.t.Fatalf("settings: %d %v, want %d %s", got, body, status, code)
		}
		return body
	}
}

func (g *gate) address(port int, user, password string) string {
	u, _ := url.Parse(g.through())
	u.Host, u.User, u.Path = fmt.Sprintf("127.0.0.1:%d", port), url.UserPassword(user, password), "/"+workload.Database
	return u.String()
}

// throughPool is the application's address of the pool, with its certificate
// verified.
func (g *gate) throughPool() string { return g.address(g.ports.Low+1, "shop", "shop") }

func (g *gate) direct() string { return g.address(g.ports.Low, "shop", "shop") }

func TestPoolCarriesPostgreSQL(t *testing.T) {
	for _, mode := range []string{"transaction", "session"} {
		t.Run(mode, func(t *testing.T) {
			g := newGate(t)
			path := g.pooled(mode, nil)
			psql := func(args ...string) string {
				t.Helper()
				out, err := exec.CommandContext(t.Context(), "psql", append([]string{"--no-psqlrc", "-tA", "-v", "ON_ERROR_STOP=1", g.throughPool()}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("psql: %v\n%s", err, out)
				}
				return strings.TrimSpace(string(out))
			}
			if got := psql("-c", "SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()"); got != "t" {
				t.Errorf("the pool does not encrypt to the server: %q", got)
			}
			file := filepath.Join(t.TempDir(), "rows")
			psql("-c", `\copy (SELECT n, repeat(md5(n::text), 10) FROM generate_series(1, 20000) n) TO '`+file+`'`)
			psql("-c", "CREATE TABLE copied (n int, text text)", "-c", `\copy copied FROM '`+file+`'`)
			if got := psql("-c", "SELECT count(*) || ' ' || bool_and(text = repeat(md5(n::text), 10)) FROM copied"); got != "20000 true" {
				t.Errorf("after copying: %q", got)
			}

			// Many clients share few connections, each with prepared statements
			// of the same names and different meaning.
			backends, clients := map[int32]bool{}, 12
			if mode == "session" {
				clients = 3
			}
			var mu sync.Mutex
			var wg sync.WaitGroup
			for c := range clients {
				conn := connect(t, g.throughPool())
				wg.Go(func() {
					if _, err := conn.Prepare(t.Context(), "same", fmt.Sprintf("SELECT $1::int + %d, pg_backend_pid(), pg_sleep(0.002)", c)); err != nil {
						t.Error(err)
						return
					}
					for i := range 30 {
						var sum int
						var pid int32
						if err := conn.QueryRow(t.Context(), "same", i).Scan(&sum, &pid, nil); err != nil || sum != i+c {
							t.Errorf("client %d: %d %v", c, sum, err)
							return
						}
						mu.Lock()
						backends[pid] = true
						mu.Unlock()
					}
				})
			}
			wg.Wait()
			if len(backends) == 0 || len(backends) > 3 {
				t.Errorf("%d clients used %d server connections, want at most 3", clients, len(backends))
			}
			if s := g.status(path); s.Pool == nil || s.Active > 4 {
				t.Errorf("%+v", s)
			}
		})
	}
}

func TestPoolCancelsTheRightQuery(t *testing.T) {
	g := newGate(t)
	g.pooled("transaction", nil)
	victim, other := connect(t, g.throughPool()), connect(t, g.throughPool())
	results := make([]chan error, 2)
	for i, conn := range []*pgx.Conn{victim, other} {
		results[i] = make(chan error, 1)
		go func() { _, err := conn.Exec(t.Context(), "SELECT pg_sleep(3)"); results[i] <- err }()
	}
	watch := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	eventually(t, "both sleeping", func() bool {
		return texts(t, watch, "SELECT count(*)::text FROM pg_stat_activity WHERE query = 'SELECT pg_sleep(3)'")[0] == "2"
	})
	if err := victim.PgConn().CancelRequest(t.Context()); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := <-results[0]; !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Errorf("cancelled query: %v", err)
	}
	if err := <-results[1]; err != nil {
		t.Errorf("another client's query was cancelled: %v", err)
	}
}

func TestPoolAccess(t *testing.T) {
	g := newGate(t)
	path := g.pooled("transaction", map[string]any{"wait_seconds": 3})
	refused := func(name, address string) {
		t.Helper()
		if conn, err := pgx.Connect(t.Context(), address); err == nil {
			_ = conn.Close(t.Context())
			t.Errorf("let in: %s", name)
		}
	}
	port := g.ports.Low + 1
	connect(t, g.throughPool())
	refused("a wrong password", g.address(port, "shop", "shoq"))
	refused("no password", g.address(port, "shop", ""))
	refused("a superuser", g.address(port, "postgres", os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD")))
	refused("another database", strings.Replace(g.throughPool(), "/"+workload.Database, "/postgres", 1))
	refused("the console", strings.Replace(g.address(port, "pgbouncer", ""), "/"+workload.Database, "/pgbouncer", 1))

	// The password appears nowhere but in files of the gateway's user.
	status, err := g.remote.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seen := fmt.Sprint(status, g.expect(200, "", "GET", path, nil), g.expect(200, "", "GET", "/v1/audit", nil), g.log.String())
	if strings.Contains(seen, lookupPassword) || strings.Contains(seen, strconv.Quote(lookupPassword)) {
		t.Error("the password leaked")
	}

	// A pool that cannot work is not saved.
	for name, changes := range map[string]map[string]any{
		"wrong password": {"password": "nope"}, "a role without the function": {"user": "shop", "password": "shop"},
	} {
		body := map[string]any{"port": port, "mode": "transaction", "size": 3, "max_clients": 50, "wait_seconds": 20, "user": "dbshift_pool"}
		for key, value := range changes {
			body[key] = value
		}
		if code, got := g.do("PUT", path+"/settings", map[string]any{"epoch": 2, "reason": "test", "pool": body}); code != 422 {
			t.Errorf("%s: %d %v", name, code, got)
		}
	}
	g.limit(400, "invalid", path, 2, "transaction", map[string]any{"user": "someone", "password": ""})
	g.limit(409, "port_taken", path, 2, "transaction", map[string]any{"port": g.ports.Low})
	g.limit(400, "invalid", path, 2, "statement", nil)

	// New settings reach connected clients without cutting them off.
	conn := connect(t, g.throughPool())
	if got := g.limit(200, "", path, 2, "transaction", map[string]any{"size": 5, "password": ""}); got["epoch"] != 3.0 || got["acked_at"] == nil {
		t.Errorf("%v", got)
	}
	exec1(t, conn, "SELECT 1")
	// Without the pool, its port is closed and the endpoint goes on.
	direct := connect(t, g.direct())
	if got := g.expect(200, "", "PUT", path+"/settings", map[string]any{"epoch": 3, "reason": "test", "max_connections": 1}); got["acked_at"] == nil {
		t.Errorf("%v", got)
	}
	refused("a pool that was turned off", g.throughPool())
	exec1(t, direct, "SELECT 1")
	refused("more than the limit", g.direct())
	if n := g.count("SELECT count(*) FROM dbshift.secrets"); n != 1 {
		t.Errorf("%d secrets are left, want the connection's", n)
	}
}

// While an endpoint is closed, pooled applications wait. A transaction that
// was open may finish first.
func TestPoolWaitsWhileClosed(t *testing.T) {
	g := newGate(t)
	path := g.pooled("transaction", nil)
	busy, idle, direct := connect(t, g.throughPool()), connect(t, g.throughPool()), connect(t, g.direct())
	exec1(t, busy, "CREATE TABLE t (n int)")
	exec1(t, idle, "SELECT 1")
	exec1(t, busy, "BEGIN")
	exec1(t, busy, "INSERT INTO t VALUES (1)")

	closed := g.expect(200, "", "PUT", path+"/state", map[string]any{"state": "closed", "epoch": 2, "drain_seconds": 4, "reason": "test"})
	if closed["acked_at"] != nil {
		t.Error("confirmed while a transaction was open")
	}
	waited := make(chan error, 1)
	began := time.Now()
	go func() { _, err := idle.Exec(t.Context(), "INSERT INTO t VALUES (2)"); waited <- err }()
	exec1(t, busy, "INSERT INTO t VALUES (3)")
	exec1(t, busy, "COMMIT")
	exec1(t, direct, "SELECT 1") // nobody knows whether it has a transaction
	g.assertSynced()
	if g.expect(200, "", "GET", path, nil)["acked_at"] != nil {
		t.Error("confirmed while a direct connection was open")
	}
	eventually(t, "confirmed", func() bool { g.assertSynced(); return g.expect(200, "", "GET", path, nil)["acked_at"] != nil })
	if err := direct.Ping(t.Context()); err == nil {
		t.Error("a direct connection outlived its time")
	}
	watch := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	eventually(t, "without connections", func() bool {
		return texts(t, watch, "SELECT count(*)::text FROM pg_stat_activity WHERE datname = '"+workload.Database+"' AND backend_type = 'client backend'")[0] == "0"
	})
	eventually(t, "waiting", func() bool { p := g.status(path).Pool; return p.Paused && p.Waiting == 1 })
	select {
	case err := <-waited:
		t.Fatalf("a query got through a closed endpoint: %v", err)
	default:
	}
	g.set(200, "", path, "open", 3)
	if err := <-waited; err != nil {
		t.Errorf("a waiting query failed after %v: %v", time.Since(began), err)
	}
	if got := texts(t, busy, "SELECT string_agg(n::text, ',' ORDER BY n) FROM t"); got[0] != "1,2,3" {
		t.Errorf("rows: %v", got)
	}
}

// An application must learn that its transaction may not have happened. Nobody
// may run it again in the meantime.
func TestPoolNeverRepeatsATransaction(t *testing.T) {
	g := newGate(t)
	path := g.pooled("transaction", nil)
	conn := connect(t, g.throughPool())
	exec1(t, conn, "CREATE TABLE once (n serial, at timestamptz DEFAULT clock_timestamp())")
	failed := make(chan error, 1)
	go func() {
		_, err := conn.Exec(t.Context(), "INSERT INTO once SELECT FROM pg_sleep(1.5)")
		failed <- err
	}()
	watch := connect(t, inDatabase(t, "DBSHIFT_TEST_SOURCE", "postgres", workload.Database))
	eventually(t, "running", func() bool {
		return texts(t, watch, "SELECT count(*)::text FROM pg_stat_activity WHERE query LIKE 'INSERT INTO once%' AND state = 'active' AND pid <> pg_backend_pid()")[0] == "1"
	})
	g.set(200, "", path, "closed", 2)
	if err := <-failed; err == nil {
		t.Error("the application was not told")
	}
	g.set(200, "", path, "open", 3)
	exec1(t, connect(t, g.throughPool()), "SELECT 1")
	time.Sleep(2500 * time.Millisecond)
	// PostgreSQL notices a lost client only when it answers, so the first
	// attempt may have committed. A second one would show.
	if n := texts(t, watch, "SELECT count(*)::text FROM once")[0]; n != "0" && n != "1" {
		t.Errorf("one insert ran %s times", n)
	}
}

// With a pool and time to finish, closing and opening loses nothing and
// applications see no error at all.
func TestPoolHidesClosingFromWriters(t *testing.T) {
	g := newGate(t)
	path := g.pooled("transaction", map[string]any{"size": 4})
	stop := writing(t, g.throughPool(), 9)
	for epoch := 2; epoch < 12; epoch += 2 {
		time.Sleep(600 * time.Millisecond)
		g.expect(200, "", "PUT", path+"/state", map[string]any{"state": "closed", "epoch": epoch, "drain_seconds": 10, "reason": "test"})
		eventually(t, "confirmed", func() bool { g.assertSynced(); return g.expect(200, "", "GET", path, nil)["acked_at"] != nil })
		g.set(200, "", path, "open", epoch+1)
	}
	time.Sleep(600 * time.Millisecond)
	outcomes := stop()
	source, err := workload.Connect(t.Context(), superuser(t, "DBSHIFT_TEST_SOURCE"), workload.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close(context.Background()) }()
	report, err := workload.Check(t.Context(), source, outcomes)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", report)
	// Stopping the workload itself can cut each of the four writers once.
	if !report.OK() || report.Acknowledged < 300 || report.Rejected != 0 || report.Unknown > 4 {
		t.Errorf("%+v", report)
	}
}

func TestPoolComesBack(t *testing.T) {
	g := newGate(t)
	path := g.pooled("transaction", nil)
	pid := func() int {
		out, _ := exec.CommandContext(t.Context(), "pgrep", "-f", g.state+".*pgbouncer.ini").Output()
		n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
		return n
	}
	first := pid()
	if first == 0 {
		t.Fatal("no PgBouncer found")
	}
	works := func() bool {
		conn, err := pgx.Connect(t.Context(), g.throughPool())
		if err == nil {
			_ = conn.Close(t.Context())
		}
		return err == nil
	}
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "started again", works)
	second := pid()
	if second == first {
		t.Error("the process was not replaced")
	}
	// A killed gateway takes its PgBouncer along and starts a new one, without
	// a control plane.
	g.kill()
	eventually(t, "gone", func() bool { return pid() == 0 })
	g.start()
	eventually(t, "back with the gateway", works)

	// One that is closed must be closed after a restart too.
	g.set(200, "", path, "closed", 2)
	g.kill()
	g.start()
	eventually(t, "paused", func() bool { p := g.status(path).Pool; return p != nil && p.Paused })
	if g.status(path).Route.State != gateway.Closed {
		t.Error("the endpoint is open")
	}
}
