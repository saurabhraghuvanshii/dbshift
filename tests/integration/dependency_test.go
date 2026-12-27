//go:build integration

package integration

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
)

// nearby is a PostgreSQL without Docker's address translation in front of it,
// like one on a machine of its own. Clients use addresses such as 127.0.0.3,
// as if they were on other machines.
type nearby struct {
	t         *testing.T
	container string
	port      int
}

func newNearby(t *testing.T) nearby {
	t.Helper()
	compose, err := os.ReadFile("../../deploy/compose/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	image := regexp.MustCompile(`postgres:18\S+`).FindString(string(compose))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := nearby{t, os.Getenv("DBSHIFT_TEST_PROJECT") + "-nearby", listener.Addr().(*net.TCPAddr).Port}
	_ = listener.Close()
	out, err := exec.Command("docker", "run", "--detach", "--rm", "--network", "host", "--name", n.container, "--env", "POSTGRES_PASSWORD=nearby",
		image, "-c", fmt.Sprintf("port=%d", n.port), "-c", "listen_addresses=127.0.0.1").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "--force", "--volumes", n.container).Run() })
	eventually(t, "PostgreSQL is ready", func() bool {
		conn, err := pgx.Connect(t.Context(), n.url(n.port, "postgres", "nearby"))
		if err != nil {
			return false
		}
		return conn.Close(t.Context()) == nil
	})
	t.Setenv("DBSHIFT_ALLOWED_DESTINATIONS", fmt.Sprintf("%s,127.0.0.1/32:%d", os.Getenv("DBSHIFT_ALLOWED_DESTINATIONS"), n.port))
	return n
}

func (n nearby) url(port int, role, password string) string {
	return fmt.Sprintf("postgres://%s:%s@127.0.0.1:%d/postgres?sslmode=prefer", role, password, port)
}

// from connects as an application on another machine would.
func (n nearby) from(address string, port int, role, application string) *pgx.Conn {
	n.t.Helper()
	cfg, err := pgx.ParseConfig(n.url(port, role, "app"))
	if err != nil {
		n.t.Fatal(err)
	}
	cfg.RuntimeParams["application_name"] = application
	cfg.DialFunc = (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(address)}}).DialContext
	conn, err := pgx.ConnectConfig(n.t.Context(), cfg)
	if err != nil {
		n.t.Fatal(err)
	}
	n.t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// use returns who uses one server.
func (c *client) use(connectionID string) (use map[string]any, consumers []string) {
	c.t.Helper()
	use = c.expect(200, "", "GET", "/v1/dependencies?connection_id="+connectionID, nil)["servers"].([]any)[0].(map[string]any)
	for _, item := range use["consumers"].([]any) {
		one := item.(map[string]any)
		consumers = append(consumers, fmt.Sprintf("%s %s %s %s %s", one["via"], one["address"], one["role"], one["application"], one["state"]))
	}
	return use, consumers
}

func (c *client) untilUsed(connectionID string, want ...string) map[string]any {
	c.t.Helper()
	var use map[string]any
	var got []string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if use, got = c.use(connectionID); !slices.ContainsFunc(want, func(one string) bool { return !slices.Contains(got, one) }) {
			return use
		}
	}
	c.t.Fatalf("got  %q\nwant %q", got, want)
	return nil
}

func TestDependenciesAreFound(t *testing.T) {
	n := newNearby(t)
	admin := connect(t, n.url(n.port, "postgres", "nearby"))
	for _, role := range []string{"shop", "billing", "reports", "late", "pooled"} {
		exec1(t, admin, "CREATE ROLE "+role+" LOGIN PASSWORD 'app'")
	}
	if out, err := exec.Command("psql", "--no-psqlrc", "--quiet", "-v", "ON_ERROR_STOP=1", "-f", "../../deploy/pgbouncer/setup.sql", n.url(n.port, "postgres", "nearby")).CombinedOutput(); err != nil {
		t.Fatalf("setup.sql: %v\n%s", err, out)
	}
	exec1(t, admin, "ALTER ROLE dbshift_pool PASSWORD 'app'")
	g := newGate(t)
	g.measureWith(g.remote)
	settings := map[string]any{"host": "127.0.0.1", "port": n.port, "username": "postgres", "password": "nearby", "tls_mode": "disable", "ca_cert": ""}
	id := g.expect(201, "", "POST", "/v1/connections", connection(t, "nearby", "DBSHIFT_TEST_SOURCE", settings))["id"].(string)
	path := "/v1/endpoints/" + g.expect(201, "", "POST", "/v1/endpoints", g.request(id, g.ports.Low, map[string]any{"name": "Shop"}))["id"].(string)
	g.limit(200, "", path, 1, "transaction", map[string]any{"password": "app"})

	// Direct ones, from other machines, from the gateway's and from the server's.
	n.from("127.0.0.2", n.port, "billing", "billing-jobs")
	n.from("127.0.0.1", n.port, "reports", "nightly")
	if out, err := exec.Command("docker", "exec", "--detach", n.container, "psql", fmt.Sprintf("port=%d user=postgres application_name=cron", n.port), "-c", "SELECT pg_sleep(120)").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Proxied and pooled ones. PostgreSQL sees the gateway's address for both.
	shop := n.from("127.0.0.3", g.ports.Low, "shop", "shop-web")
	pooled := n.from("127.0.0.4", g.ports.Low+1, "pooled", "shop-api")
	if _, err := pooled.Exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, admin, "SELECT DISTINCT host(client_addr) FROM pg_stat_activity WHERE usename IN ('shop', 'pooled')"); !slices.Equal(got, []string{"127.0.0.1"}) {
		t.Fatalf("PostgreSQL sees %v, so this test proves nothing", got)
	}
	found := []string{
		"direct 127.0.0.2 billing billing-jobs connected", "direct 127.0.0.1 reports nightly connected", "direct  postgres cron connected",
		"gateway 127.0.0.3 shop shop-web connected", "pool 127.0.0.4 pooled shop-api connected",
	}
	g.untilUsed(id, found...)
	_, got := g.use(id)
	for _, one := range got {
		// The test's own session comes from 127.0.0.1 without a name.
		if !slices.Contains(found, one) && one != "direct 127.0.0.1 postgres  connected" {
			t.Errorf("unexpected: %s", one)
		}
	}

	// A connection that is gone was still there recently.
	_ = shop.Close(t.Context())
	g.untilUsed(id, "gateway 127.0.0.3 shop shop-web recent", "direct 127.0.0.2 billing billing-jobs connected")

	// While the gateway cannot say whose sessions these are, nothing is guessed.
	g.kill()
	late := n.from("127.0.0.1", n.port, "late", "")
	eventually(t, "the gateway is missed", func() bool {
		use, _ := g.use(id)
		return use["coverage"].(map[string]any)["gateway_problem"] != ""
	})
	time.Sleep(time.Second)
	if _, got := g.use(id); strings.Contains(strings.Join(got, "\n"), " late ") {
		t.Errorf("a session was attributed without the gateway: %q", got)
	}
	g.start()
	g.untilUsed(id, "direct 127.0.0.1 late  connected")
	_ = late.Close(t.Context())

	// Samples miss short sessions, but PostgreSQL counts them.
	before := g.untilUsed(id)["coverage"].(map[string]any)
	for range 40 {
		_ = n.from("127.0.0.2", n.port, "billing", "short").Close(t.Context())
	}
	eventually(t, "the short sessions are counted", func() bool {
		use, _ := g.use(id)
		now := use["coverage"].(map[string]any)
		opened, seen := now["opened"].(float64)-before["opened"].(float64), now["seen"].(float64)-before["seen"].(float64)
		return opened >= 40 && opened <= 60 && opened-seen >= 20
	})
	coverage := g.untilUsed(id)["coverage"].(map[string]any)
	if coverage["full_view"] != true || coverage["overflow_at"] != nil {
		t.Errorf("coverage %v", coverage)
	}

	// Another address is another server: what was seen says nothing about it.
	moved := connection(t, "nearby", "DBSHIFT_TEST_TARGET", nil)
	other := g.expect(201, "", "POST", "/v1/connections", func() map[string]any {
		settings["port"] = n.port
		c := connection(t, "again", "DBSHIFT_TEST_SOURCE", settings)
		return c
	}())["id"].(string)
	g.untilUsed(other, "direct 127.0.0.2 billing billing-jobs connected")
	moved["name"], moved["purpose"] = "again", "source"
	g.expect(200, "", "PUT", "/v1/connections/"+other, moved)
	if _, got := g.use(other); strings.Contains(strings.Join(got, "\n"), "billing") {
		t.Errorf("clients of the earlier server are left: %q", got)
	}
}

// Docker's published ports translate addresses. DBShift then has to say that it
// does not know, instead of calling a proxied application direct.
func TestTranslatedAddressesAreUnclear(t *testing.T) {
	g := newGate(t)
	g.measureWith(g.remote)
	id := g.source()
	g.expect(201, "", "POST", "/v1/endpoints", g.request(id, g.ports.Low, nil))
	conn := connect(t, g.through())
	exec1(t, conn, "SET application_name = 'proxied'")
	exec1(t, connect(t, superuser(t, "DBSHIFT_TEST_SOURCE")), "SET application_name = 'straight'")
	eventually(t, "both are listed as unclear, and the gateway's client by address", func() bool {
		_, got := g.use(id)
		all := strings.Join(got, "\n")
		return strings.Contains(all, "gateway 127.0.0.1   connected") &&
			regexp.MustCompile(`(?m)^unclear \S+ \S+ proxied connected$`).MatchString(all) &&
			regexp.MustCompile(`(?m)^unclear \S+ postgres straight connected$`).MatchString(all)
	})
	if _, got := g.use(id); slices.ContainsFunc(got, func(one string) bool { return strings.HasPrefix(one, "direct ") && strings.Contains(one, "proxied") }) {
		t.Errorf("a proxied application was called direct: %q", got)
	}
}

func TestDependencyWithoutMonitoringRights(t *testing.T) {
	admin := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	exec1(t, admin, "CREATE ROLE blind LOGIN PASSWORD 'blind'")
	exec1(t, admin, "GRANT EXECUTE ON FUNCTION pg_control_system(), pg_control_checkpoint() TO blind")
	t.Cleanup(func() {
		conn := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
		exec1Background(t, conn, "DROP OWNED BY blind")
		exec1Background(t, conn, "DROP ROLE blind")
	})
	s := newStack(t)
	s.measure()
	c := s.admin()
	id := c.expect(201, "", "POST", "/v1/connections", connection(t, "blind", "DBSHIFT_TEST_SOURCE", map[string]any{"username": "blind", "password": "blind"}))["id"].(string)
	use := c.untilUsed(id, "unclear  postgres  connected")
	if use["coverage"].(map[string]any)["full_view"] != false {
		t.Errorf("coverage %v", use["coverage"])
	}
}

func TestDeclaredDependencies(t *testing.T) {
	s := newStack(t)
	s.measure()
	c := s.admin()
	id := c.source()
	exec1(t, connect(t, superuser(t, "DBSHIFT_TEST_SOURCE")), "SET application_name = 'known'")
	declare := func(status int, code string, changes map[string]any) string {
		t.Helper()
		body := map[string]any{"connection_id": id, "name": "Shop", "owner": "Shop team", "note": "", "database": "", "role": "", "application": "", "address": "", "reason": "test"}
		for key, value := range changes {
			body[key] = value
		}
		made, _ := c.expect(status, code, "POST", "/v1/dependencies", body)["id"].(string)
		return made
	}
	declare(400, "invalid", nil) // nothing to recognize it by
	declare(400, "invalid", map[string]any{"address": "10.0.0.1/8"})
	declare(400, "invalid", map[string]any{"address": "shop.internal"})
	declare(400, "invalid", map[string]any{"role": "a\nb"})
	declare(404, "not_found", map[string]any{"role": "shop", "connection_id": "00000000-0000-0000-0000-000000000000"})
	known := declare(201, "", map[string]any{"application": "known", "role": "postgres"})
	declare(409, "name_taken", map[string]any{"role": "other"})
	missing := declare(201, "", map[string]any{"name": "Yearly report", "role": "yearly"})
	declare(201, "", map[string]any{"name": "Office", "address": "203.0.113.0/24"})

	c.untilUsed(id, "direct "+dockerAddress(c, id)+" postgres known connected")
	state := func(name string) map[string]any {
		use, _ := c.use(id)
		for _, item := range use["dependencies"].([]any) {
			if item := item.(map[string]any); item["name"] == name {
				return item
			}
		}
		return nil
	}
	if got := state("Shop"); got["state"] != "connected" || got["last_seen"] == nil {
		t.Errorf("%v", got)
	}
	for _, name := range []string{"Yearly report", "Office"} {
		if got := state(name); got["state"] != "never" || got["last_seen"] != nil {
			t.Errorf("%v", got)
		}
	}
	use, _ := c.use(id)
	for _, item := range use["consumers"].([]any) {
		one := item.(map[string]any)
		if declared := one["declared"].([]any); (one["application"] == "known") != (len(declared) == 1 && declared[0] == known) {
			t.Errorf("declared as %v: %v", declared, one)
		}
	}

	// Yearly was seen once, long ago.
	s.exec(`INSERT INTO dbshift.consumers (connection_id, via, address, role, database, application, replication, connections, first_seen, last_seen)
		VALUES ('` + id + `', 'direct', '10.0.0.9', 'yearly', 'postgres', '', false, 1, now() - interval '80 days', now() - interval '8 days'),
		       ('` + id + `', 'direct', '10.0.0.9', 'forgotten', 'postgres', '', false, 1, now() - interval '99 days', now() - interval '91 days')`)
	if got := state("Yearly report"); got["state"] != "stale" {
		t.Errorf("%v", got)
	}
	eventually(t, "clients not seen for 90 days are dropped", func() bool {
		_, got := c.use(id)
		all := strings.Join(got, "\n")
		return strings.Contains(all, " yearly ") && !strings.Contains(all, " forgotten ")
	})

	viewer := s.withRole(c, "viewer", auth.Viewer)
	viewer.expect(200, "", "GET", "/v1/dependencies", nil)
	viewer.expect(403, "forbidden", "DELETE", "/v1/dependencies/"+missing, map[string]any{"reason": "test"})
	c.expect(400, "invalid", "DELETE", "/v1/dependencies/"+missing, map[string]any{"reason": ""})
	c.expect(204, "", "DELETE", "/v1/dependencies/"+missing, map[string]any{"reason": "test"})
	c.expect(404, "not_found", "DELETE", "/v1/dependencies/"+missing, map[string]any{"reason": "test"})
	if n := s.count("SELECT count(*) FROM dbshift.audit_log WHERE action LIKE 'dependency.%' AND outcome = 'success'"); n != 4 {
		t.Errorf("%d changes audited, want 4", n)
	}
}

// Application names can hold anything, so their number is limited.
func TestTooManyClientsAreReported(t *testing.T) {
	s := newStack(t)
	c := s.admin()
	id := c.source()
	s.exec(`INSERT INTO dbshift.consumers (connection_id, via, role, database, application, replication, connections)
		SELECT '` + id + `', 'direct', 'r', 'd', 'job-' || n, false, 1 FROM generate_series(1, 1000) n`)
	exec1(t, connect(t, superuser(t, "DBSHIFT_TEST_SOURCE")), "SET application_name = 'one more'")
	s.measure()
	eventually(t, "the limit is reported", func() bool {
		use, got := c.use(id)
		coverage, _ := use["coverage"].(map[string]any)
		return coverage != nil && coverage["overflow_at"] != nil && len(got) <= 1000
	})
}

// source registers the lab's source.
func (c *client) source() string { return c.server("source", "DBSHIFT_TEST_SOURCE", nil).id }

// dockerAddress is where the source sees this machine.
func dockerAddress(c *client, _ string) string {
	return texts(c.t, connect(c.t, superuser(c.t, "DBSHIFT_TEST_SOURCE")), "SELECT host(client_addr) FROM pg_stat_activity WHERE pid = pg_backend_pid()")[0]
}
