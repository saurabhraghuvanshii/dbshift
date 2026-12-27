//go:build integration

package integration

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/telemetry"
)

// These tests share the lab servers with others, so they must not run in
// parallel, and each removes what it made.

// measure runs the collector that ships, only more often.
func (s *stack) measure() { s.measureWith(nil) }

// measureWith also asks a gateway.
func (s *stack) measureWith(remote *gateway.Client) {
	s.t.Helper()
	scanner, err := newScanner(s.pool)
	if err != nil {
		s.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(s.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		telemetry.New(telemetry.Config{
			Log: slog.New(slog.NewJSONHandler(s.log, nil)), Scanner: scanner, Gateway: remote, Every: 300 * time.Millisecond, Poll: 50 * time.Millisecond,
		}).Run(ctx)
	}()
	s.t.Cleanup(func() { cancel(); <-done })
}

type measuredServer struct {
	*client
	id string
}

func (c *client) server(name, addressVar string, changes map[string]any) measuredServer {
	c.t.Helper()
	return measuredServer{c, c.expect(201, "", "POST", "/v1/connections", connection(c.t, name, addressVar, changes))["id"].(string)}
}

// until loads the server until seen returns true.
func (m measuredServer) until(what string, seen func(body, server map[string]any) bool) map[string]any {
	m.t.Helper()
	var body map[string]any
	for deadline := time.Now().Add(100 * time.Second); time.Now().Before(deadline); time.Sleep(150 * time.Millisecond) {
		body = m.expect(200, "", "GET", "/v1/servers/"+m.id, nil)
		var server map[string]any
		if measured, _ := body["measured"].(map[string]any); measured != nil {
			server = measured["server"].(map[string]any)
		}
		if seen(body, server) {
			return body
		}
	}
	m.t.Fatalf("never seen: %s\n%v", what, body)
	return nil
}

// alert returns the open or resolved alert of a kind, or nil.
func alert(body map[string]any, list, kind string) map[string]any {
	for _, item := range body[list].([]any) {
		if item := item.(map[string]any); item["kind"] == kind {
			return item
		}
	}
	return nil
}

func slotNamed(server map[string]any, name string) map[string]any {
	if server == nil {
		return nil
	}
	for _, item := range server["slots"].([]any) {
		if item := item.(map[string]any); item["name"] == name {
			return item
		}
	}
	return nil
}

const makeWAL = "SELECT pg_logical_emit_message(false, 'test', repeat('x', 1000000)) FROM generate_series(1, 20)"

func (m measuredServer) limits(wal, lag int) {
	m.t.Helper()
	m.expect(204, "", "PUT", "/v1/connections/"+m.id+"/limits", map[string]any{"wal_bytes": wal, "lag_bytes": lag, "reason": "test"})
}

func TestInactiveSlotIsReportedAndNeverDeleted(t *testing.T) {
	for _, version := range []string{"DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_PG15", "DBSHIFT_TEST_PG16", "DBSHIFT_TEST_PG17", "DBSHIFT_TEST_PG19"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel() // each has a server of its own, and mostly waits
			s := newStack(t)
			s.measure()
			super := connect(t, superuser(t, version))
			exec1(t, super, "SELECT pg_create_physical_replication_slot('forgotten', true)")
			t.Cleanup(func() {
				exec1Background(t, connect(t, superuser(t, version)), "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = 'forgotten'")
			})
			server := s.admin().server("source", version, nil)
			exec1(t, super, makeWAL)
			server.until("WAL kept by a slot that nobody reads", func(body, state map[string]any) bool {
				slot := slotNamed(state, "forgotten")
				return slot != nil && slot["active"] == false && slot["retained_bytes"].(float64) > 19e6 && slot["inactive_since"] != nil &&
					state["full_view"] == true && state["wal_dir_bytes"].(float64) > 0 && len(state["senders"].([]any)) == 0
			})
			// What is kept says nothing about lag: there is no reader to be behind.
			body := server.until("a history", func(body, _ map[string]any) bool { return len(body["samples"].([]any)) > 0 })
			for _, sample := range body["samples"].([]any) {
				if sample := sample.(map[string]any); sample["behind_bytes"] != nil {
					t.Errorf("lag without a reader: %v", sample)
				}
			}
			body = server.until("an alert", func(body, _ map[string]any) bool { return alert(body, "alerts", "slot_inactive") != nil })
			if found := alert(body, "alerts", "slot_inactive"); found["subject"] != "forgotten" || !strings.Contains(found["message"].(string), "never deletes") {
				t.Errorf("%v", found)
			}
			if alert(body, "alerts", "replay_lag") != nil {
				t.Error("kept WAL was reported as lag")
			}
			if left := texts(t, super, "SELECT slot_name::text FROM pg_replication_slots WHERE slot_name = 'forgotten'"); len(left) != 1 {
				t.Fatal("the slot is gone")
			}
			if owners := body["slot_owners"].(map[string]any); len(owners) != 0 {
				t.Errorf("DBShift claims a slot of someone else: %v", owners)
			}
			exec1(t, super, "SELECT pg_drop_replication_slot('forgotten')")
			server.until("the alert is over", func(body, _ map[string]any) bool {
				return alert(body, "alerts", "slot_inactive") == nil && alert(body, "resolved", "slot_inactive") != nil
			})
			if !strings.Contains(s.log.String(), `"alert opened"`) || !strings.Contains(s.log.String(), `"alert resolved"`) {
				t.Error("the log does not mention the alert")
			}
		})
	}
}

func TestSlotThatLosesItsWALIsCritical(t *testing.T) {
	s := newStack(t)
	s.measure()
	super := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	reset := []string{"SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = 'doomed'", "ALTER SYSTEM RESET max_slot_wal_keep_size", "SELECT pg_reload_conf()"}
	t.Cleanup(func() {
		conn := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
		for _, sql := range reset {
			exec1Background(t, conn, sql)
		}
	})
	exec1(t, super, "ALTER SYSTEM SET max_slot_wal_keep_size = '32MB'")
	exec1(t, super, "SELECT pg_reload_conf()")
	exec1(t, super, "SELECT pg_create_physical_replication_slot('doomed', true)")
	server := s.admin().server("source", "DBSHIFT_TEST_SOURCE", nil)
	server.until("the limit", func(_, state map[string]any) bool {
		return state != nil && state["slot_limit_bytes"] == float64(32<<20) && slotNamed(state, "doomed")["safe_bytes"] != nil
	})
	for range 5 {
		exec1(t, super, makeWAL)
		exec1(t, super, "SELECT pg_switch_wal()")
	}
	server.until("the risk", func(body, _ map[string]any) bool { return alert(body, "alerts", "slot_at_risk") != nil })
	exec1(t, super, "CHECKPOINT")
	body := server.until("the loss", func(body, _ map[string]any) bool { return alert(body, "alerts", "slot_lost") != nil })
	if found := alert(body, "alerts", "slot_lost"); found["severity"] != "critical" || found["subject"] != "doomed" {
		t.Errorf("%v", found)
	}
}

func TestLagIsNotRetention(t *testing.T) {
	l, s := newLab(t), newStack(t)
	s.work()
	s.measure()
	plan := s.admin().livePlan("DBSHIFT_TEST_SOURCE")
	plan.startLive()
	plan.wait("READY", "cutover", 2*time.Minute)
	saved := plan.expect(200, "", "GET", plan.path, nil)
	source := measuredServer{plan.client, saved["source_id"].(string)}
	target := measuredServer{plan.client, saved["target_id"].(string)}
	source.limits(1<<30, 8<<20)

	// The copy has the source's logins, and is still measured.
	target.until("the standby", func(body, state map[string]any) bool {
		if state == nil || state["in_recovery"] != true || body["problem"] != "" {
			return false
		}
		measured := body["measured"].(map[string]any)
		return measured["disk_free_bytes"].(float64) > 0 && measured["disk_total_bytes"].(float64) > measured["disk_free_bytes"].(float64)
	})

	// Stop replay only. The target still receives and stores everything, so the
	// source keeps next to nothing, while the target falls behind.
	standby := connect(t, superuser(t, "DBSHIFT_TEST_TARGET"))
	exec1(t, standby, "SELECT pg_wal_replay_pause()")
	super := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	exec1(t, super, makeWAL)
	body := source.until("lag without retention", func(body, state map[string]any) bool {
		if len(state["senders"].([]any)) != 1 || alert(body, "alerts", "replay_lag") == nil {
			return false
		}
		sender, slot := state["senders"].([]any)[0].(map[string]any), state["slots"].([]any)[0].(map[string]any)
		return sender["replay_behind"].(float64) > 19e6 && sender["flush_behind"].(float64) < 1e6 && sender["sent_behind"].(float64) < 1e6 &&
			slot["retained_bytes"].(float64) < 1e6
	})
	if alert(body, "alerts", "slot_inactive") != nil || alert(body, "alerts", "wal_size") != nil {
		t.Errorf("lag was reported as retention: %v", body["alerts"])
	}
	slot := body["measured"].(map[string]any)["server"].(map[string]any)["slots"].([]any)[0].(map[string]any)
	if owner, _ := body["slot_owners"].(map[string]any)[slot["name"].(string)].(map[string]any); owner == nil || owner["active"] != true || owner["migration_name"] != "live" {
		t.Errorf("owner %v", body["slot_owners"])
	}
	exec1(t, standby, "SELECT pg_wal_replay_resume()")
	source.until("the target has caught up", func(body, state map[string]any) bool {
		senders := state["senders"].([]any)
		return alert(body, "alerts", "replay_lag") == nil && len(senders) == 1 && senders[0].(map[string]any)["replay_behind"].(float64) < 1e6
	})

	// And the other way round: nobody is connected, so the source keeps WAL.
	source.limits(16<<20, 8<<20)
	l.docker("stop", container("lab-target"))
	defer l.docker("start", container("lab-target"))
	exec1(t, super, makeWAL)
	body = source.until("retention without lag", func(body, state map[string]any) bool {
		return len(state["senders"].([]any)) == 0 && state["slots"].([]any)[0].(map[string]any)["retained_bytes"].(float64) > 19e6 && alert(body, "alerts", "wal_size") != nil
	})
	if alert(body, "alerts", "replay_lag") != nil {
		t.Error("retention was reported as lag")
	}
	// The target cannot be reached for a minute.
	body = target.until("an unreachable server", func(body, _ map[string]any) bool { return alert(body, "alerts", "unreachable") != nil })
	if body["problem"] == "" {
		t.Error("no reason given")
	}
	l.docker("start", container("lab-target"))
	target.until("recovery", func(body, state map[string]any) bool {
		return body["problem"] == "" && alert(body, "alerts", "unreachable") == nil
	})
	plan.act(plan.client, 202, "", "abort", map[string]any{})
	plan.wait("ABORTED", "", time.Minute)
	l.assertRestored()
	target.until("the original target", func(body, state map[string]any) bool { return body["problem"] == "" && state["in_recovery"] == false })
	assertNoPassword(t, s, "lab-source", "lab-target")
}

func TestArchivingIsMeasured(t *testing.T) {
	s := newStack(t)
	super := func(sql ...string) {
		t.Helper()
		conn := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
		defer func() { _ = conn.Close(context.Background()) }()
		for _, each := range sql {
			exec1(t, conn, each)
		}
	}
	// Not with the test's context, which has ended when the cleanup runs.
	restart := func() {
		t.Helper()
		if out, err := exec.Command("docker", "restart", container("lab-source")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
			conn, err := pgx.Connect(context.Background(), superuser(t, "DBSHIFT_TEST_SOURCE"))
			if err == nil {
				_ = conn.Close(context.Background())
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the source did not come back")
			}
		}
	}
	super("ALTER SYSTEM SET archive_mode = on", "ALTER SYSTEM SET archive_command = 'false'")
	restart()
	t.Cleanup(func() {
		conn := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
		exec1Background(t, conn, "ALTER SYSTEM RESET archive_mode")
		exec1Background(t, conn, "ALTER SYSTEM RESET archive_command")
		restart()
	})
	s.measure()
	server := s.admin().server("source", "DBSHIFT_TEST_SOURCE", nil)
	super(makeWAL, "SELECT pg_switch_wal()")
	server.until("failing archiving", func(body, state map[string]any) bool {
		if alert(body, "alerts", "archive") == nil {
			return false
		}
		archive := state["archive"].(map[string]any)
		return archive["mode"] == "on" && archive["failed"].(float64) > 0 && archive["waiting"].(float64) > 0
	})
	super("ALTER SYSTEM SET archive_command = 'true'", "SELECT pg_reload_conf()", "SELECT pg_switch_wal()")
	server.until("archiving again", func(body, state map[string]any) bool {
		return alert(body, "alerts", "archive") == nil && state["archive"].(map[string]any)["archived"].(float64) > 0
	})
}

func TestServerAccess(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	server := admin.server("source", "DBSHIFT_TEST_SOURCE", nil)
	body := server.expect(200, "", "GET", "/v1/servers/"+server.id, nil)
	if body["measured"] != nil || body["measured_at"] != nil {
		t.Error("something was measured before the collector ran")
	}
	viewer := s.withRole(admin, "viewer", "viewer")
	path := "/v1/connections/" + server.id + "/limits"
	change := func(wal, lag any) map[string]any {
		return map[string]any{"wal_bytes": wal, "lag_bytes": lag, "reason": "test"}
	}
	viewer.expect(200, "", "GET", "/v1/servers", nil)
	viewer.expect(200, "", "GET", "/v1/alerts", nil)
	viewer.expect(403, "forbidden", "PUT", path, change(1<<30, 1<<30))
	s.browser().expect(401, "unauthenticated", "GET", "/v1/servers", nil)
	admin.expect(400, "invalid", "PUT", path, change(0, 1<<30))
	admin.expect(400, "invalid", "PUT", path, change(1<<30, -1))
	admin.expect(400, "invalid", "PUT", path, map[string]any{"wal_bytes": 1 << 30, "lag_bytes": 1 << 30})
	admin.expect(400, "invalid", "GET", "/v1/servers/"+server.id+"?hours=9", nil)
	admin.expect(404, "not_found", "GET", "/v1/servers/00000000-0000-4000-8000-000000000000", nil)
	server.limits(5<<30, 1<<20)
	if got := server.expect(200, "", "GET", "/v1/servers/"+server.id, nil)["limits"].(map[string]any); got["wal_bytes"] != float64(5<<30) {
		t.Errorf("limits %v", got)
	}
	if n := s.count("SELECT count(*) FROM dbshift.audit_log WHERE action = 'connection.limits' AND outcome = 'success' AND reason = 'test'"); n != 1 {
		t.Errorf("%d audit records", n)
	}

	// With pg_monitor missing, hidden values are unknown rather than zero.
	super := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
	drop := "DROP ROLE IF EXISTS plain"
	exec1(t, super, drop)
	exec1(t, super, "CREATE ROLE plain LOGIN PASSWORD '"+os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD")+"'")
	t.Cleanup(func() { exec1Background(t, connect(t, superuser(t, "DBSHIFT_TEST_SOURCE")), drop) })
	s.measure()
	admin.server("plain", "DBSHIFT_TEST_SOURCE", map[string]any{"username": "plain"}).until("a limited view", func(body, state map[string]any) bool {
		return state != nil && state["full_view"] == false && state["wal_dir_bytes"] == nil && state["archive"].(map[string]any)["waiting"] == nil && state["position"] != nil
	})
	server.until("both", func(_, state map[string]any) bool { return state != nil })
	admin.expect(204, "", "DELETE", "/v1/connections/"+server.id, map[string]any{"reason": "x"})
	admin.expect(404, "not_found", "GET", "/v1/servers/"+server.id, nil)
}

func TestUpgradeMeasuresExistingConnections(t *testing.T) {
	conn := connect(t, newDatabase(t))
	migrations, err := metadata.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := metadata.Migrate(t.Context(), conn, migrations[:6]); err != nil {
		t.Fatal(err)
	}
	exec1(t, conn, `WITH s AS (INSERT INTO dbshift.secrets VALUES (gen_random_uuid(), 'k', '') RETURNING id)
		INSERT INTO dbshift.connections (name, purpose, adapter, host, port, database, username, tls_mode, secret_id, discovery)
		SELECT 'old', 'source', 'postgresql', 'h', 1, 'd', 'u', 'disable', id, '{}' FROM s`)
	if _, err := metadata.Migrate(t.Context(), conn, migrations); err != nil {
		t.Fatal(err)
	}
	if due := texts(t, conn, "SELECT c.name FROM dbshift.server_status s JOIN dbshift.connections c ON c.id = s.connection_id WHERE next_measure_at <= now()"); len(due) != 1 {
		t.Errorf("due: %v", due)
	}
}
