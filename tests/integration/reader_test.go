//go:build integration

package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Readers may be behind, and only whoever connects to one gets one. The writer
// always shows what was just written.
func TestReaderPolicy(t *testing.T) {
	_ = newLab(t)
	g := newGate(t)
	g.work()
	plan := g.livePlan("DBSHIFT_TEST_SOURCE")
	plan.startLive()
	plan.wait("READY", "cutover", 2*time.Minute)

	source := g.expect(200, "", "GET", plan.path, nil)["source_id"].(string)
	// The copy has the source's logins, so it can be registered as a standby.
	standby := g.expect(201, "", "POST", "/v1/connections", connection(t, "standby", "DBSHIFT_TEST_TARGET", nil))["id"].(string)
	g.expect(409, "not_routable", "POST", "/v1/endpoints", g.request(standby, g.ports.Low, nil))
	g.expect(409, "not_standby", "POST", "/v1/endpoints", g.request(source, g.ports.Low, map[string]any{"role": "reader"}))
	g.expect(201, "", "POST", "/v1/endpoints", g.request(source, g.ports.Low, nil))
	reader := g.expect(201, "", "POST", "/v1/endpoints", g.request(standby, g.ports.Low+1, map[string]any{"role": "reader"}))
	path := "/v1/endpoints/" + reader["id"].(string)

	reading := strings.Replace(g.through(), fmt.Sprintf(":%d/", g.ports.Low), fmt.Sprintf(":%d/", g.ports.Low+1), 1)
	writes, reads := connect(t, g.through()), connect(t, reading)
	control := connect(t, superuser(t, "DBSHIFT_TEST_TARGET"))
	t.Cleanup(func() {
		exec1Background(t, connect(t, superuser(t, "DBSHIFT_TEST_SOURCE")), "DROP TABLE IF EXISTS seen")
	})
	exec1(t, writes, "CREATE TABLE seen (n int)")
	one := func(conn *pgx.Conn, sql string, args ...any) (text string) {
		t.Helper()
		if err := conn.QueryRow(t.Context(), sql, args...).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	// The way to read one's own writes from a reader, as docs/gateway.md has it.
	position := one(writes, "SELECT pg_current_wal_insert_lsn()::text")
	caughtUp := func(position string) bool {
		return one(reads, "SELECT (pg_last_wal_replay_lsn() >= $1::text::pg_lsn)::text", position) == "true"
	}
	eventually(t, "caught up", func() bool { return caughtUp(position) })

	exec1(t, control, "SELECT pg_wal_replay_pause()")
	exec1(t, writes, "INSERT INTO seen VALUES (1)")
	position = one(writes, "SELECT pg_current_wal_insert_lsn()::text")
	if got := one(writes, "SELECT count(*)::text FROM seen"); got != "1" {
		t.Errorf("the writer shows %s rows", got)
	}
	if got := one(reads, "SELECT count(*)::text FROM seen"); got != "0" || caughtUp(position) {
		t.Errorf("a paused reader shows %s rows", got)
	}
	if _, err := reads.Exec(t.Context(), "INSERT INTO seen VALUES (2)"); err == nil {
		t.Error("a reader accepted a write")
	}
	exec1(t, control, "SELECT pg_wal_replay_resume()")
	eventually(t, "caught up again", func() bool { return caughtUp(position) })
	if got := one(reads, "SELECT count(*)::text FROM seen"); got != "1" {
		t.Errorf("after waiting for the position, the reader shows %s rows", got)
	}

	// Someone promotes the standby by hand. It could now accept writes that the
	// writer never sees, so the reader closes by itself.
	g.measure()
	exec1(t, control, "SELECT pg_promote()")
	eventually(t, "closed", func() bool { g.assertSynced(); return g.expect(200, "", "GET", path, nil)["state"] == "closed" })
	if err := reads.Ping(t.Context()); err == nil {
		t.Error("the promoted server can still be reached")
	}
}
