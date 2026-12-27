//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/dbshift/internal/api"
	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/routing"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
	"github.com/saurabhraghuvanshii/dbshift/internal/workload"
)

// gate is a real gateway process and a control plane API that commands it.
type gate struct {
	*client
	admin  string // address of the gateway's control API
	remote *gateway.Client
	ports  gateway.Ports
	state  string // directory
	// kill ends the gateway without warning. start runs it again with the
	// routes it had.
	kill, start func()
}

func newGate(t *testing.T) *gate {
	t.Helper()
	ports, err := gateway.ParsePorts(os.Getenv("DBSHIFT_GATEWAY_PORTS"))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{admin: listener.Addr().String(), ports: ports}
	_ = listener.Close()
	g.remote = &gateway.Client{URL: &url.URL{Scheme: "http", Host: g.admin}, Token: os.Getenv("DBSHIFT_GATEWAY_TOKEN")}
	g.state = t.TempDir()
	g.start = func() {
		// It must work without the metadata database.
		g.kill = launch(t, "gateway", g.admin, []string{"DBSHIFT_GATEWAY_ADMIN_ADDR=" + g.admin, "DBSHIFT_GATEWAY_STATE_DIR=" + g.state, "DBSHIFT_METADATA_URL="})
	}
	g.start()
	s := newStackWith(t, func(cfg *api.Config) {
		cfg.Routes, cfg.Ports, cfg.GatewayHost = routing.New(cfg.Log, cfg.Store, g.remote), ports, "127.0.0.1"
	})
	g.client = s.admin()
	return g
}

func (g *gate) source() string {
	g.t.Helper()
	return g.expect(201, "", "POST", "/v1/connections", connection(g.t, "source", "DBSHIFT_TEST_SOURCE", nil))["id"].(string)
}

func (g *gate) request(connectionID string, port int, changes map[string]any) map[string]any {
	body := map[string]any{"name": "app " + strconv.Itoa(port), "role": "writer", "port": port, "connection_id": connectionID, "database": "postgres", "reason": "test"}
	for key, value := range changes {
		body[key] = value
	}
	return body
}

// endpoint adds one on the first port and returns its path.
func (g *gate) endpoint() string {
	g.t.Helper()
	made := g.expect(201, "", "POST", "/v1/endpoints", g.request(g.source(), g.ports.Low, nil))
	if made["acked_at"] == nil || made["problem"] != "" {
		g.t.Fatalf("the gateway did not confirm: %v", made)
	}
	return "/v1/endpoints/" + made["id"].(string)
}

func (g *gate) set(status int, code, path, state string, epoch int) map[string]any {
	g.t.Helper()
	return g.expect(status, code, "PUT", path+"/state", map[string]any{"state": state, "epoch": epoch, "reason": "test"})
}

// through is the superuser's address for the source behind the first port,
// with the certificate checked against the gateway's name.
func (g *gate) through() string {
	g.t.Helper()
	u, err := url.Parse(superuser(g.t, "DBSHIFT_TEST_SOURCE"))
	if err != nil {
		g.t.Fatal(err)
	}
	u.Host = fmt.Sprintf("127.0.0.1:%d", g.ports.Low)
	return u.String()
}

func (g *gate) status(path string) gateway.EndpointStatus {
	g.t.Helper()
	status, err := g.remote.Status(g.t.Context())
	if err != nil {
		g.t.Fatal(err)
	}
	for _, e := range status.Endpoints {
		if strings.HasSuffix(path, e.Route.ID) {
			return e
		}
	}
	g.t.Fatalf("the gateway has no %s", path)
	return gateway.EndpointStatus{}
}

func (g *gate) assertRefused() {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(g.t.Context(), 10*time.Second)
	defer cancel()
	if conn, err := pgx.Connect(ctx, g.through()); err == nil {
		_ = conn.Close(ctx)
		g.t.Fatal("a closed endpoint let a connection in")
	}
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("never %s", what)
}

func TestGatewayCarriesPostgreSQL(t *testing.T) {
	g := newGate(t)
	path := g.endpoint()

	psql := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "psql", append([]string{"--no-psqlrc", "-tA", "-v", "ON_ERROR_STOP=1", g.through()}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("psql: %v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := psql("-c", "SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()"); got != "t" {
		t.Errorf("psql is not encrypted: %q", got)
	}
	file := filepath.Join(t.TempDir(), "rows")
	psql("-c", `\copy (SELECT n, repeat(md5(n::text), 10) FROM generate_series(1, 50000) n) TO '`+file+`'`)
	got := psql("-c", "CREATE TEMP TABLE copied (n int, text text)", "-c", `\copy copied FROM '`+file+`'`,
		"-c", "SELECT count(*) || ' ' || bool_and(text = repeat(md5(n::text), 10)) FROM copied")
	if !strings.HasSuffix(got, "50000 true") {
		t.Errorf("after copying in both directions: %q", got)
	}

	conn := connect(t, g.through())
	exec1(t, conn, "SET statement_timeout = '60s'")
	if _, err := conn.Prepare(t.Context(), "add", "SELECT $1::int + $2::int"); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		var sum int
		if err := conn.QueryRow(t.Context(), "add", i, 1).Scan(&sum); err != nil || sum != i+1 {
			t.Fatalf("prepared statement: %d %v", sum, err)
		}
	}
	// Cancelling opens a second connection, which must find the same server.
	failed := make(chan error, 1)
	go func() { _, err := conn.Exec(t.Context(), "SELECT pg_sleep(50)"); failed <- err }()
	direct := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	eventually(t, "sleeping", func() bool {
		return texts(t, direct, "SELECT count(*)::text FROM pg_stat_activity WHERE query = 'SELECT pg_sleep(50)'")[0] == "1"
	})
	if err := conn.PgConn().CancelRequest(t.Context()); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := <-failed; !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Errorf("cancelled query: %v", err)
	}

	eventually(t, "down to one connection", func() bool { return g.status(path).Active == 1 })
	copied, err := os.Stat(file) // went through once in each direction
	if err != nil {
		t.Fatal(err)
	}
	if s := g.status(path); s.Total < 5 || s.Failed != 0 || s.BytesOut < copied.Size() || s.BytesIn < copied.Size() {
		t.Errorf("accounting: %+v", s)
	}
	eventually(t, "ready", func() bool { code, _, _ := readiness(t, "http://"+g.admin); return code == 200 })
	_ = conn.Close(context.Background())
	eventually(t, "idle", func() bool { return g.status(path).Active == 0 })

	// A name that the certificate lacks is noticed by the application.
	u, _ := url.Parse(g.through())
	u.Host = "localhost:" + u.Port()
	if conn, err := pgx.Connect(t.Context(), u.String()); err == nil {
		_ = conn.Close(t.Context())
		t.Error("a certificate for another name was accepted")
	}
}

func TestGatewayRefusesStaleRoutes(t *testing.T) {
	g := newGate(t)
	path := g.endpoint()
	first := g.status(path).Route
	conn := connect(t, g.through())

	if closed := g.set(200, "", path, "closed", 1); closed["epoch"] != 2.0 || closed["acked_at"] == nil {
		t.Fatalf("%v", closed)
	}
	if err := conn.Ping(t.Context()); err == nil {
		t.Error("a connection survived closing")
	}
	g.assertRefused()
	// Someone who still sees epoch 1, and a control plane that was delayed.
	g.set(409, "stale_epoch", path, "closed", 1)
	assertCode := func(route gateway.Route, code string) {
		t.Helper()
		_, err := g.remote.Apply(t.Context(), route)
		var refused *gateway.Error
		if !errors.As(err, &refused) || refused.Code != code {
			t.Errorf("epoch %d: %v, want %s", route.Epoch, err, code)
		}
	}
	assertCode(first, gateway.Stale)
	conflicting := first
	conflicting.Epoch = 2
	assertCode(conflicting, gateway.Conflict)
	g.assertRefused()

	// Of several people who open it at the same time, one wins.
	var wg sync.WaitGroup
	codes := make([]int, 5)
	for i := range codes {
		wg.Go(func() {
			codes[i], _ = g.do("PUT", path+"/state", map[string]any{"state": "open", "epoch": 2, "reason": "race"})
		})
	}
	wg.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 409, 409, 409, 409}) {
		t.Errorf("concurrent changes: %v", codes)
	}
	connect(t, g.through())
	if n := g.count("SELECT count(*) FROM dbshift.audit_log WHERE action IN ('endpoint.create', 'endpoint.close', 'endpoint.open') AND outcome = 'success'"); n != 3 {
		t.Errorf("%d changes audited, want 3", n)
	}

	// The gateway is ahead of a metadata database that was restored.
	ahead := first
	ahead.Epoch, ahead.State = 9, gateway.Closed
	if _, err := g.remote.Apply(t.Context(), ahead); err != nil {
		t.Fatal(err)
	}
	if got := g.set(200, "", path, "closed", 3); !strings.Contains(got["problem"].(string), "epoch 9") || got["acked_at"] != nil {
		t.Errorf("%v", got)
	}
	if got := g.status(path).Route; got != ahead {
		t.Errorf("the gateway now follows %+v", got)
	}
}

func TestGatewayRemovesEndpoints(t *testing.T) {
	g := newGate(t)
	path := g.endpoint()
	route := g.status(path).Route
	source := g.expect(200, "", "GET", path, nil)["connection_id"].(string)
	g.expect(409, "in_use", "DELETE", "/v1/connections/"+source, map[string]any{"reason": "test"})

	// While the gateway is away, the removal waits for it.
	g.kill()
	g.expect(204, "", "DELETE", path, map[string]any{"epoch": 1, "reason": "test"})
	if got := g.expect(200, "", "GET", path, nil); got["state"] != "removed" || got["acked_at"] != nil {
		t.Errorf("%v", got)
	}
	g.set(409, "stale_epoch", path, "open", 2)
	g.start()
	g.assertSynced()
	g.expect(404, "not_found", "GET", path, nil)
	g.assertRefused()
	if _, err := g.remote.Apply(t.Context(), route); err == nil {
		t.Error("a late command brought the endpoint back")
	}
	g.expect(204, "", "DELETE", "/v1/connections/"+source, map[string]any{"reason": "test"})
}

func (g *gate) box() *secret.Box {
	g.t.Helper()
	box, err := secret.NewBox(os.Getenv("DBSHIFT_SECRET_KEY"))
	if err != nil {
		g.t.Fatal(err)
	}
	return box
}

func (g *gate) assertSynced() {
	g.t.Helper()
	if _, err := routing.New(slog.New(slog.DiscardHandler), metadata.NewStore(g.pool, g.box()), g.remote).Sync(g.t.Context()); err != nil {
		g.t.Fatal(err)
	}
}

func TestGatewayOutlivesTheControlPlane(t *testing.T) {
	g := newGate(t)
	// This control plane is a process of its own, next to the one in the test,
	// which does nothing unless it is asked.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	controlPlane := func() (kill func()) {
		return launch(t, "control-plane", addr, []string{"DBSHIFT_CONTROL_PLANE_ADDR=" + addr,
			"DBSHIFT_METADATA_URL=" + g.pool.Config().ConnString(), "DBSHIFT_GATEWAY_ADMIN_URL=http://" + g.admin}, "serve")
	}
	kill := controlPlane()
	path := g.endpoint()
	conn := connect(t, g.through())
	kill()

	// Existing and new connections do not notice.
	exec1(t, conn, "SELECT 1")
	exec1(t, connect(t, g.through()), "SELECT 1")
	// Nor does a gateway that restarts in the meantime.
	g.kill()
	if err := conn.Ping(t.Context()); err == nil {
		t.Error("a connection outlived its gateway")
	}
	g.start()
	conn = connect(t, g.through())

	// A change made meanwhile takes effect once a control plane is back.
	id := strings.TrimPrefix(path, "/v1/endpoints/")
	who := auth.Principal{Kind: auth.KindSystem, Label: "test"}
	if err := metadata.NewStore(g.pool, nil).SetEndpointState(t.Context(), who, id, 1, gateway.Closed, 0, "test"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second) // longer than the control plane takes
	exec1(t, conn, "SELECT 1")
	if g.status(path).Route.Epoch != 1 {
		t.Fatal("something changed the route without a control plane")
	}
	controlPlane()
	eventually(t, "confirmed", func() bool { return g.expect(200, "", "GET", path, nil)["acked_at"] != nil })
	if err := conn.Ping(t.Context()); err == nil {
		t.Error("a connection survived closing")
	}
	g.assertRefused()
}

// Every write that an application was told is committed must be there, also if
// its connections were cut again and again.
func TestGatewayLosesNoAcknowledgedWrite(t *testing.T) {
	g := newGate(t)
	path := g.endpoint()
	t.Cleanup(func() {
		exec1Background(t, connect(t, superuser(t, "DBSHIFT_TEST_SOURCE")), "DROP DATABASE IF EXISTS "+workload.Database+" WITH (FORCE)")
	})
	stop := writing(t, g.through(), 8)
	direct := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	for epoch := 1; epoch < 11; epoch += 2 {
		time.Sleep(700 * time.Millisecond)
		g.set(200, "", path, "closed", epoch)
		// The gateway's answer means that nobody is left on its side. The
		// server notices a moment later.
		eventually(t, "without writers", func() bool {
			return texts(t, direct, "SELECT count(*)::text FROM pg_stat_activity WHERE datname = '"+workload.Database+"' AND backend_type = 'client backend'")[0] == "0"
		})
		g.set(200, "", path, "open", epoch+1)
	}
	time.Sleep(time.Second)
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
	t.Logf("%+v; gateway: %+v", report, g.status(path))
	if !report.OK() || report.Acknowledged < 500 {
		t.Errorf("%+v", report)
	}
}

func TestGatewayEndpointRules(t *testing.T) {
	g := newGate(t)
	direct := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	exec1(t, direct, "CREATE DATABASE gateway_other")
	t.Cleanup(func() {
		exec1Background(t, connect(t, superuser(t, "DBSHIFT_TEST_SOURCE")), "DROP DATABASE gateway_other")
	})
	source := g.source()
	target := g.expect(201, "", "POST", "/v1/connections", connection(t, "target", "DBSHIFT_TEST_TARGET", map[string]any{"purpose": "target"}))["id"].(string)
	low := g.ports.Low
	for name, c := range map[string]struct {
		status  int
		code    string
		changes map[string]any
	}{
		"a target":          {409, "not_routable", map[string]any{"connection_id": target}},
		"unknown database":  {409, "not_routable", map[string]any{"database": "nope"}},
		"reader on primary": {409, "not_standby", map[string]any{"role": "reader"}},
		"unknown role":      {400, "invalid", map[string]any{"role": "both"}},
		"unknown server":    {404, "not_found", map[string]any{"connection_id": "00000000-0000-4000-8000-000000000000"}},
		"port":              {400, "invalid", map[string]any{"port": low - 1}},
		"no reason":         {400, "invalid", map[string]any{"reason": ""}},
		"no name":           {400, "invalid", map[string]any{"name": ""}},
	} {
		if status, body := g.do("POST", "/v1/endpoints", g.request(source, low, c.changes)); status != c.status {
			t.Errorf("%s: %d %v, want %d %s", name, status, body, c.status, c.code)
		}
	}
	made := g.expect(201, "", "POST", "/v1/endpoints", g.request(source, low, nil))
	path := "/v1/endpoints/" + made["id"].(string)
	g.expect(409, "database_routed", "POST", "/v1/endpoints", g.request(source, low+1, nil))
	g.expect(409, "port_taken", "POST", "/v1/endpoints", g.request(source, low, map[string]any{"name": "other", "database": "gateway_other"}))

	// Editing the connection must not become a cutover without its checks.
	g.expect(409, "endpoint_server", "PUT", "/v1/connections/"+source, connection(t, "source", "DBSHIFT_TEST_TARGET", nil))
	g.expect(409, "endpoint_server", "PUT", "/v1/connections/"+source, connection(t, "source", "DBSHIFT_TEST_SOURCE", map[string]any{"purpose": "target"}))
	g.expect(200, "", "PUT", "/v1/connections/"+source, connection(t, "renamed", "DBSHIFT_TEST_SOURCE", nil))
	if got := g.expect(200, "", "GET", path, nil); got["epoch"] != 1.0 || got["connection_name"] != "renamed" {
		t.Errorf("%v", got)
	}

	// The same server at another address is a new route.
	store := metadata.NewStore(g.pool, g.box())
	known, err := store.Connection(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	moved := metadata.ConnectionInput{Name: "renamed", Purpose: "source", Host: "localhost", Port: known.Port, Database: known.Database,
		Username: known.Username, Password: secret.Value(os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD")), TLSMode: known.TLSMode, CACert: known.CACert}
	if err := store.ReplaceConnection(t.Context(), auth.Principal{Kind: auth.KindSystem, Label: "test"}, source, moved, &known.Discovery); err != nil {
		t.Fatal(err)
	}
	// A promoted copy says it is the same server, but has another timeline.
	promoted := known.Discovery
	promoted.Timeline++
	elsewhere := moved
	elsewhere.Host = "127.0.0.1"
	if err := store.ReplaceConnection(t.Context(), auth.Principal{Kind: auth.KindSystem, Label: "test"}, source, elsewhere, &promoted); !errors.Is(err, metadata.ErrEndpointServer) {
		t.Errorf("the writer could move to a promoted copy: %v", err)
	}
	g.assertSynced()
	if got := g.expect(200, "", "GET", path, nil); got["epoch"] != 2.0 || got["backend_host"] != "localhost" || got["acked_at"] == nil {
		t.Errorf("%v", got)
	}
	connect(t, g.through())

	// The gateway serves something that this database never heard of.
	stray := gateway.Route{ID: "stray", Name: "stray", Listen: low + 5, State: gateway.Closed, Host: "127.0.0.1", Port: 1, Epoch: 1}
	if _, err := g.remote.Apply(t.Context(), stray); err != nil {
		t.Fatal(err)
	}
	g.assertSynced()
	if got := g.status("stray").Route; got != stray {
		t.Errorf("an unknown endpoint was changed: %+v", got)
	}

	without := newStack(t).admin()
	id := without.expect(201, "", "POST", "/v1/connections", connection(t, "source", "DBSHIFT_TEST_SOURCE", nil))["id"].(string)
	without.expect(409, "no_gateway", "POST", "/v1/endpoints", g.request(id, low, nil))
	if view := without.expect(200, "", "GET", "/v1/endpoints", nil)["gateway"].(map[string]any); view["configured"] != false || view["status"] != nil {
		t.Errorf("%v", view)
	}
}

func TestGatewayNameIsCheckedInCertificates(t *testing.T) {
	for host, status := range map[string]string{"127.0.0.1": "pass", "gateway.invalid": "warning"} {
		s := newStackWith(t, func(cfg *api.Config) { cfg.GatewayHost = host })
		_, checks := s.admin().plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", "physical").check()
		for _, id := range []string{"source_gateway_name", "target_gateway_name"} {
			if !slices.Contains(checks[status], id) {
				t.Errorf("%s: %s is not among %s: %v", host, id, status, checks)
			}
		}
	}
}
