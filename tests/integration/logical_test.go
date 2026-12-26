//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/workload"
)

// These tests replicate real databases between real servers. They share the
// servers, so they must not run in parallel, and each removes what it made.

// inDatabase returns the address of a database for a role.
func inDatabase(t *testing.T, addressVar, role, database string) string {
	t.Helper()
	url := strings.Replace(superuser(t, addressVar), "://postgres:", "://"+role+":", 1)
	return strings.Replace(url, "/postgres?", "/"+database+"?", 1)
}

// shop has one of everything that logical replication can move but could get
// wrong. It belongs to DBShift's role, which is not a superuser.
const shop = `
	CREATE TYPE status AS ENUM ('new', 'paid');
	CREATE DOMAIN price AS numeric(10, 2) CHECK (VALUE >= 0);
	CREATE TABLE customers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text NOT NULL, details json);
	CREATE TABLE orders (
		id serial, placed date NOT NULL, customer bigint NOT NULL REFERENCES customers, state status NOT NULL DEFAULT 'new',
		total price NOT NULL, taxed numeric GENERATED ALWAYS AS (total * 1.2) STORED, PRIMARY KEY (id, placed)) PARTITION BY RANGE (placed);
	CREATE TABLE orders_old PARTITION OF orders FOR VALUES FROM (MINVALUE) TO ('2026-01-01');
	CREATE TABLE orders_new PARTITION OF orders FOR VALUES FROM ('2026-01-01') TO (MAXVALUE);
	CREATE TABLE history (entry bigserial PRIMARY KEY, customer bigint);
	CREATE FUNCTION remember() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO history (customer) VALUES (NEW.id); RETURN NEW; END $$;
	CREATE TRIGGER remember AFTER INSERT ON customers FOR EACH ROW EXECUTE FUNCTION remember();
	CREATE TABLE keyless (word text, amount int);
	ALTER TABLE keyless REPLICA IDENTITY FULL;
	CREATE SCHEMA "Odd Name";
	CREATE TABLE "Odd Name"."Ta'ble" ("Key" uuid PRIMARY KEY DEFAULT gen_random_uuid(), data bytea, tags text[]);
	CREATE VIEW paid AS SELECT * FROM orders WHERE state = 'paid';
	CREATE SEQUENCE unused START 7;
	CREATE SEQUENCE countdown INCREMENT -5 MINVALUE -1000 MAXVALUE 100 START 100;
	INSERT INTO customers (name, details) SELECT 'Customer ' || n, '{"b": 1, "a": 2}' FROM generate_series(1, 2000) n;
	INSERT INTO orders (placed, customer, total) SELECT date '2025-01-01' + n % 700, n, n FROM generate_series(1, 2000) n;
	INSERT INTO keyless SELECT 'word', n FROM generate_series(1, 50) n;
	INSERT INTO "Odd Name"."Ta'ble" (data, tags) SELECT decode(md5(n::text), 'hex'), ARRAY['a', NULL, n::text] FROM generate_series(1, 100) n;
	SELECT nextval('countdown'), nextval('countdown');`

// edits changes rows in every way while they are replicated.
const edits = `
	INSERT INTO customers (name) SELECT 'Late ' || n FROM generate_series(1, 300) n;
	UPDATE customers SET name = name || '!' WHERE id % 3 = 0;
	DELETE FROM orders WHERE id % 5 = 0;
	DELETE FROM customers WHERE id > 2100;
	UPDATE orders SET placed = placed + 400, state = 'paid' WHERE id % 7 = 0;
	UPDATE keyless SET amount = -amount WHERE amount % 2 = 0;
	DELETE FROM keyless WHERE amount = 1;
	UPDATE "Odd Name"."Ta'ble" SET tags = NULL WHERE "Key" IN (SELECT "Key" FROM "Odd Name"."Ta'ble" LIMIT 10);
	TRUNCATE history;
	INSERT INTO customers (name) VALUES ('After the truncate');
	SELECT nextval('countdown');`

func makeShop(t *testing.T, addressVar string) {
	t.Helper()
	exec1(t, connect(t, inDatabase(t, addressVar, "dbshift", "postgres")), "CREATE DATABASE shop")
	conn := connect(t, inDatabase(t, addressVar, "dbshift", "shop"))
	exec1(t, conn, shop)
}

type pairOfServers struct {
	*testing.T
	source, target string
}

// newPair removes everything a logical run could leave when the test ends.
func newPair(t *testing.T, source, target string) pairOfServers {
	t.Helper()
	t.Cleanup(func() {
		to, from := connect(t, superuser(t, target)), connect(t, superuser(t, source))
		for _, database := range []string{"shop", workload.Database} {
			if conn, err := pgx.Connect(context.Background(), inDatabase(t, target, "postgres", database)); err == nil {
				for _, name := range texts(t, conn, "SELECT subname::text FROM pg_subscription WHERE subdbid = (SELECT oid FROM pg_database WHERE datname = current_database())") {
					exec1Background(t, conn, "ALTER SUBSCRIPTION "+name+" DISABLE")
					exec1Background(t, conn, "ALTER SUBSCRIPTION "+name+" SET (slot_name = NONE)")
					exec1Background(t, conn, "DROP SUBSCRIPTION "+name)
				}
				_ = conn.Close(context.Background())
			}
			exec1Background(t, to, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		}
		time.Sleep(200 * time.Millisecond)
		exec1Background(t, from, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE NOT active")
		for _, database := range []string{"shop", workload.Database} {
			exec1Background(t, from, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		}
	})
	return pairOfServers{t, source, target}
}

func texts(t *testing.T, conn *pgx.Conn, sql string) []string {
	t.Helper()
	rows, err := conn.Query(context.Background(), sql)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// while connects for as long as fn runs. A connection that stays open would
// keep an abort from dropping the database.
func while(t *testing.T, url string, fn func(*pgx.Conn)) {
	t.Helper()
	conn := connect(t, url)
	defer func() { _ = conn.Close(context.Background()) }()
	fn(conn)
}

// contents returns every row and sequence value of a database.
func contents(t *testing.T, url string) map[string]string {
	t.Helper()
	conn := connect(t, url)
	defer func() { _ = conn.Close(context.Background()) }()
	exec1(t, conn, "SET timezone = 'UTC'")
	found := map[string]string{}
	for _, name := range texts(t, conn, `SELECT format('%I.%I', schemaname, tablename) FROM pg_tables WHERE schemaname !~ '^pg_' AND schemaname <> 'information_schema'`) {
		found[name] = strings.Join(texts(t, conn, "SELECT t::text FROM "+name+" t ORDER BY 1"), "\n")
	}
	for _, name := range texts(t, conn, "SELECT format('%I.%I', schemaname, sequencename) FROM pg_sequences") {
		found[name] = texts(t, conn, "SELECT last_value || ' ' || is_called FROM "+name)[0]
	}
	return found
}

// assertSame waits until both sides hold the same rows and sequence values.
// Nothing may write to the source in the meantime.
func (p pairOfServers) assertSame(database string) {
	p.Helper()
	want := contents(p.T, inDatabase(p.T, p.source, "postgres", database))
	var different []string
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		have := contents(p.T, inDatabase(p.T, p.target, "postgres", database))
		different = nil
		for name := range want {
			if have[name] != want[name] {
				different = append(different, name)
			}
		}
		if len(different) == 0 && len(have) == len(want) {
			return
		}
	}
	p.Fatalf("%s is not the same on both sides: %v", database, different)
}

// assertRemoved checks that an abort left nothing of a run.
func (p pairOfServers) assertRemoved(databases ...string) {
	p.Helper()
	from, to := connect(p.T, superuser(p.T, p.source)), connect(p.T, superuser(p.T, p.target))
	if slots := texts(p.T, from, "SELECT slot_name::text FROM pg_replication_slots"); len(slots) > 0 {
		p.Errorf("slots left on the source: %v", slots)
	}
	for _, database := range databases {
		conn := connect(p.T, inDatabase(p.T, p.source, "postgres", database))
		if left := texts(p.T, conn, "SELECT pubname::text FROM pg_publication"); len(left) > 0 {
			p.Errorf("publications left in %s: %v", database, left)
		}
	}
	if left := texts(p.T, to, "SELECT datname::text FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres'"); len(left) > 0 {
		p.Errorf("databases left on the target: %v", left)
	}
	if left := texts(p.T, to, "SELECT subname::text FROM pg_subscription"); len(left) > 0 {
		p.Errorf("subscriptions left on the target: %v", left)
	}
}

var labNames = map[string]string{
	"DBSHIFT_TEST_SOURCE": "lab-source", "DBSHIFT_TEST_TARGET": "lab-target",
	"DBSHIFT_TEST_PG15": "lab-15", "DBSHIFT_TEST_PG16": "lab-16", "DBSHIFT_TEST_PG17": "lab-17", "DBSHIFT_TEST_PG19": "lab-19",
}

func (p pairOfServers) plan(c *client, replication string, databases ...string) planned {
	p.Helper()
	source := c.expect(201, "", "POST", "/v1/connections", connection(p.T, "source", p.source, map[string]any{"replication_address": replication}))
	target := c.expect(201, "", "POST", "/v1/connections", connection(p.T, "target", p.target, map[string]any{"purpose": "target"}))
	created := c.expect(201, "", "POST", "/v1/migrations", map[string]any{
		"name": "logical", "strategy": "logical", "source_id": source["id"], "target_id": target["id"], "databases": databases,
	})
	return planned{c, "/v1/migrations/" + created["id"].(string)}
}

func (p pairOfServers) livePlan(c *client, databases ...string) planned {
	p.Helper()
	return p.plan(c, labNames[p.source]+":5432", databases...)
}

func (p planned) abort() {
	p.t.Helper()
	p.act(p.client, 202, "", "abort", map[string]any{})
	p.wait("ABORTED", "", time.Minute)
}

func assertNoPassword(t *testing.T, s *stack, services ...string) {
	t.Helper()
	logs := map[string]string{"control plane": s.log.String()}
	for _, service := range services {
		out, err := exec.Command("docker", "logs", container(service)).CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		logs[service] = string(out)
	}
	for name, log := range logs {
		if strings.Contains(log, os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD")) {
			t.Errorf("the %s log contains the password", name)
		}
	}
}

func TestLogicalReplicationAcrossVersions(t *testing.T) {
	for _, versions := range [][2]string{
		{"DBSHIFT_TEST_PG15", "DBSHIFT_TEST_TARGET"}, {"DBSHIFT_TEST_PG16", "DBSHIFT_TEST_TARGET"},
		{"DBSHIFT_TEST_PG17", "DBSHIFT_TEST_TARGET"}, {"DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_PG19"},
	} {
		t.Run(labNames[versions[0]]+" to "+labNames[versions[1]], func(t *testing.T) {
			p, s := newPair(t, versions[0], versions[1]), newStack(t)
			makeShop(t, p.source)
			s.work()
			plan := p.livePlan(s.admin(), "shop")
			plan.startLive()
			plan.wait("READY", "cutover", 2*time.Minute)
			from := connect(t, inDatabase(t, p.source, "dbshift", "shop"))
			exec1(t, from, edits)
			p.assertSame("shop")

			// The target can take over: sequences continue after the last value,
			// and its triggers, defaults and constraints work.
			while(t, inDatabase(t, p.target, "dbshift", "shop"), func(to *pgx.Conn) {
				exec1(t, to, "INSERT INTO customers (name) VALUES ('Written on the target')")
				if _, err := to.Exec(t.Context(), "INSERT INTO orders (placed, customer, total) VALUES ('2026-01-01', -1, 1)"); err == nil {
					t.Error("the target does not enforce foreign keys")
				}
			})
			plan.abort()
			p.assertRemoved("shop")
			assertNoPassword(t, s, labNames[p.source], labNames[p.target])
		})
	}
}

func TestLogicalReplicationLosesNothing(t *testing.T) {
	p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
	makeShop(t, p.source)
	stopWriting := writing(t, inDatabase(t, p.source, "dbshift", "postgres"), 7)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if len(texts(t, connect(t, superuser(t, p.source)), "SELECT datname::text FROM pg_database WHERE datname = '"+workload.Database+"'")) == 1 {
			break
		}
	}
	time.Sleep(time.Second) // the generator makes its tables
	s.work()
	admin := s.admin()
	plan := p.livePlan(admin, "shop", workload.Database)
	plan.startLive()
	run := plan.wait("READY", "cutover", 2*time.Minute)
	plan.act(admin, 409, "not_available", "approve", map[string]any{"gate": "cutover", "plan_hash": run["plan_hash"]})

	// Writes go on while each server restarts.
	for _, service := range []string{"lab-target", "lab-source"} {
		if out, err := exec.Command("docker", "restart", container(service)).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		time.Sleep(5 * time.Second)
	}
	outcomes := stopWriting()
	report := compare(t, outcomes)
	t.Logf("%d acknowledged, %d rejected, %d unknown of which %d exist", report.Acknowledged, report.Rejected, report.Unknown, report.UnknownPresent)
	if !report.OK() || report.Acknowledged < 500 {
		t.Errorf("%+v", report)
	}
	p.assertSame("shop")
	if run := plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any); run["state"] != "READY" {
		t.Errorf("after restarts the run is %v: %v", run["state"], run["last_error"])
	}

	measured := plan.expect(200, "", "GET", plan.path+"/replication", nil)["databases"].([]any)
	if len(measured) != 2 {
		t.Fatalf("measured %v", measured)
	}
	for _, each := range measured {
		database := each.(map[string]any)
		target := database["target"].(map[string]any)
		if database["problem"] != "" || target["working"] != true || target["tables"] != target["ready_tables"] || database["source"].(map[string]any)["slot"].(map[string]any)["active"] != true {
			t.Errorf("not healthy: %v", database)
		}
	}

	// Drop one acknowledged write on the target only.
	conn := connect(t, inDatabase(t, p.target, "dbshift", workload.Database))
	exec1(t, conn, "DELETE FROM operations WHERE id = (SELECT min(id) FROM operations)")
	if report := compare(t, outcomes); report.OK() || len(report.Lost) != 1 {
		t.Errorf("a dropped write was not detected: %+v", report)
	}

	// DBShift does not cut off whoever still uses the copy, but says so.
	plan.act(admin, 202, "", "abort", map[string]any{})
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		message := plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any)["last_error"].(string)
		if strings.Contains(message, "Someone is connected to the database "+workload.Database) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("last error %q", message)
		}
	}
	_ = conn.Close(t.Context())
	plan.wait("ABORTED", "", time.Minute)
	p.assertRemoved("shop", workload.Database)
	assertNoPassword(t, s, "lab-source", "lab-target")
}

func TestSchemaChangeStopsTheRun(t *testing.T) {
	p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
	makeShop(t, p.source)
	s.work()
	plan := p.livePlan(s.admin(), "shop")
	plan.startLive()
	plan.wait("READY", "cutover", 2*time.Minute)
	conn := connect(t, inDatabase(t, p.source, "dbshift", "shop"))

	// None of these changes the schema.
	exec1(t, conn, "VACUUM FULL customers")
	exec1(t, conn, "REINDEX TABLE CONCURRENTLY customers")
	time.Sleep(3 * time.Second)
	if run := plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any); run["state"] != "READY" {
		t.Fatalf("maintenance stopped the run: %v", run["last_error"])
	}

	for _, change := range [][3]string{
		{"CREATE TABLE surprise (id int PRIMARY KEY)", "DROP TABLE surprise", "table public.surprise (new)"},
		{"ALTER TABLE customers ADD COLUMN phone text", "ALTER TABLE customers DROP COLUMN phone", "table public.customers"},
	} {
		exec1(t, conn, change[0])
		run := plan.wait("NEEDS_INTERVENTION", "", 30*time.Second)
		if message := run["last_error"].(string); !strings.Contains(message, change[2]) {
			t.Errorf("after %s: %s", change[0], message)
		}
		// Resuming without undoing it leads back here, never past READY.
		exec1(t, conn, change[1])
		plan.act(plan.client, 202, "", "resume", map[string]any{})
		run = plan.until("READY", "bootstrap")
		plan.act(plan.client, 202, "", "approve", map[string]any{"gate": "bootstrap", "plan_hash": run["plan_hash"]})
		plan.wait("READY", "cutover", 30*time.Second)
	}
	p.assertSame("shop")
	plan.abort()
	p.assertRemoved("shop")
}

func TestKilledWorkerResumesLogicalRun(t *testing.T) {
	points := []string{"begun BOOTSTRAP", "returned BOOTSTRAP", "begun SYNCING", "returned SYNCING", "returned READY"}
	// Between them, the bootstrap is cut off at arbitrary moments.
	for _, delay := range []int{40, 120, 250, 400, 600, 900} {
		points = append(points, fmt.Sprintf("%dms into BOOTSTRAP", delay))
	}
	for _, at := range points {
		t.Run(at, func(t *testing.T) {
			p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
			makeShop(t, p.source)
			child := s.crashing(at)
			plan := p.livePlan(s.admin(), "shop")
			plan.startLive()
			var delay int
			if _, err := fmt.Sscanf(at, "%dms", &delay); err == nil {
				for s.count("SELECT count(*) FROM dbshift.steps WHERE state = 'BOOTSTRAP'") == 0 {
					time.Sleep(5 * time.Millisecond)
				}
				time.Sleep(time.Duration(delay) * time.Millisecond)
				_ = child.Process.Kill()
			}
			assertKilled(t, child)
			exec1(t, connect(t, inDatabase(t, p.source, "dbshift", "shop")), edits)
			s.work()
			plan.wait("READY", "cutover", 2*time.Minute)
			p.assertSame("shop")
			slots := texts(t, connect(t, superuser(t, p.source)), "SELECT slot_name::text FROM pg_replication_slots")
			if len(slots) != 1 {
				t.Errorf("slots %v", slots)
			}
			plan.abort()
			p.assertRemoved("shop")
		})
	}
}

// A new slot would start after the changes that the lost one still had to send.
func TestLostSlotIsNeverReplaced(t *testing.T) {
	p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
	makeShop(t, p.source)
	child := s.crashing("returned BOOTSTRAP")
	plan := p.livePlan(s.admin(), "shop")
	plan.startLive()
	assertKilled(t, child)
	source := connect(t, superuser(t, p.source))
	for deadline := time.Now().Add(20 * time.Second); len(texts(t, source, "SELECT slot_name::text FROM pg_replication_slots")) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("cannot drop the slot")
		}
		// Fails while the target has already connected again.
		_, _ = source.Exec(t.Context(), "SELECT pg_terminate_backend(active_pid, 1000) FROM pg_replication_slots WHERE active")
		_, _ = source.Exec(t.Context(), "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots")
	}
	exec1(t, connect(t, inDatabase(t, p.source, "dbshift", "shop")), edits)
	s.work()
	run := plan.wait("NEEDS_INTERVENTION", "", time.Minute)
	if message := fmt.Sprint(run["last_error"]); !strings.Contains(message, "slot") {
		t.Errorf("message %q", message)
	}
	if slots := texts(t, source, "SELECT slot_name::text FROM pg_replication_slots"); len(slots) != 0 {
		t.Errorf("slots %v", slots)
	}
	plan.abort()
	p.assertRemoved("shop")
}

func TestLogicalAbort(t *testing.T) {
	big := "INSERT INTO customers (name) SELECT repeat(md5(n::text), 20) FROM generate_series(1, 400000) n"
	t.Run("during the copy", func(t *testing.T) {
		p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
		makeShop(t, p.source)
		exec1(t, connect(t, inDatabase(t, p.source, "dbshift", "shop")), big)
		s.work()
		plan := p.livePlan(s.admin(), "shop")
		plan.startLive()
		source := connect(t, superuser(t, p.source))
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
			if len(texts(t, source, "SELECT slot_name::text FROM pg_replication_slots WHERE slot_name ~ '_sync_'")) > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the copy never began")
			}
		}
		plan.abort()
		p.assertRemoved("shop")
	})
	t.Run("while the target is gone", func(t *testing.T) {
		p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
		makeShop(t, p.source)
		s.work()
		plan := p.livePlan(s.admin(), "shop")
		plan.startLive()
		plan.wait("READY", "cutover", 2*time.Minute)
		docker := func(command string) {
			if out, err := exec.Command("docker", command, container("lab-target")).CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		}
		docker("stop")
		defer docker("start")
		plan.act(plan.client, 202, "", "abort", map[string]any{})
		source := connect(t, superuser(t, p.source))
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
			run := plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any)
			// The source is freed at once, but the abort is not finished.
			if run["last_error"] != "" && len(texts(t, source, "SELECT slot_name::text FROM pg_replication_slots")) == 0 {
				if run["state"] != "READY" {
					t.Errorf("an abort that cannot clean up went to %v", run["state"])
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("source not freed: %v", run["last_error"])
			}
		}
		docker("start")
		plan.wait("ABORTED", "", time.Minute)
		p.assertRemoved("shop")
	})
}

func TestLogicalRunLeavesOthersAlone(t *testing.T) {
	p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
	makeShop(t, p.source)
	s.work()
	admin := s.admin()
	target := connect(t, superuser(t, p.target))

	// Someone makes a database of that name while the approval is pending.
	plan := p.livePlan(admin, "shop")
	plan.act(admin, 202, "", "start", map[string]any{"mode": "live"})
	run := plan.wait("PREFLIGHT", "bootstrap", time.Minute)
	exec1(t, target, "CREATE DATABASE shop")
	plan.act(admin, 202, "", "approve", map[string]any{"gate": "bootstrap", "plan_hash": run["plan_hash"]})
	if run := plan.wait("NEEDS_INTERVENTION", "", time.Minute); !strings.Contains(run["last_error"].(string), "already has a database named shop") {
		t.Errorf("last error %v", run["last_error"])
	}
	plan.abort()
	if left := texts(t, target, "SELECT datname::text FROM pg_database WHERE datname = 'shop'"); len(left) != 1 {
		t.Error("the abort dropped a database that is not the run's")
	}
	// A new run does not even ask for approval.
	plan.act(admin, 202, "", "start", map[string]any{"mode": "live"})
	plan.wait("FAILED", "", time.Minute)
	exec1(t, target, "DROP DATABASE shop")
	p.assertRemoved("shop")
}

func TestTargetThatCannotReachTheSource(t *testing.T) {
	p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
	makeShop(t, p.source)
	s.work()
	plan := p.plan(s.admin(), "lab-source:1", "shop")
	plan.startLive()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		run := plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any)
		if message := run["last_error"].(string); message != "" {
			if !strings.Contains(message, "cannot connect to the source") {
				t.Errorf("last error %q", message)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no error")
		}
	}
	plan.abort()
	p.assertRemoved("shop")
	assertNoPassword(t, s, "lab-source", "lab-target")
}

func TestUnsupportedObjectsAreNeverReplicated(t *testing.T) {
	loadFixtures(t, "DBSHIFT_TEST_SOURCE")
	p, s := newPair(t, "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET"), newStack(t)
	s.work()
	plan := p.livePlan(s.admin(), "fixture_incompatible")
	plan.act(plan.client, 202, "", "start", map[string]any{"mode": "live"})
	if run := plan.wait("FAILED", "", time.Minute); !strings.Contains(run["last_error"].(string), "blockers") {
		t.Errorf("last error %v", run["last_error"])
	}
	p.assertRemoved()
}
