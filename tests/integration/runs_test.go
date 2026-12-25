//go:build integration

package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/physical"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
	"github.com/saurabhraghuvanshii/dbshift/internal/worker"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

func newScanner(pool *pgxpool.Pool) (scan.Scanner, error) {
	box, boxErr := secret.NewBox(os.Getenv("DBSHIFT_SECRET_KEY"))
	policy, policyErr := destination.Parse(os.Getenv("DBSHIFT_ALLOWED_DESTINATIONS"))
	return scan.Scanner{Store: metadata.NewStore(pool, box), Policy: policy, Agents: agents(policy)}, errors.Join(boxErr, policyErr)
}

func agents(policy destination.Policy) *agent.Client {
	return &agent.Client{Policy: policy, Files: agent.Files{
		CA:   os.Getenv("DBSHIFT_AGENT_CA_FILE"),
		Cert: os.Getenv("DBSHIFT_AGENT_CLIENT_CERT_FILE"), Key: os.Getenv("DBSHIFT_AGENT_CLIENT_KEY_FILE"),
	}}
}

// workerConfig is what ships, only more impatient.
func workerConfig(scanner scan.Scanner) worker.Config {
	return worker.Config{
		Store: scanner.Store, Poll: 20 * time.Millisecond,
		Steps:   worker.Steps{workflow.DryRun: worker.DryRunSteps(scanner), workflow.Live: physical.Steps(scanner)},
		Cleanup: map[workflow.Mode]func(context.Context, worker.Op) error{workflow.Live: physical.Cleanup(scanner)},
	}
}

// work runs the real worker with the steps that ship.
func (s *stack) work() {
	s.t.Helper()
	scanner, err := newScanner(s.pool)
	if err != nil {
		s.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(s.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		cfg := workerConfig(scanner)
		cfg.Log = slog.New(slog.NewJSONHandler(s.log, nil))
		worker.New(cfg).Run(ctx)
	}()
	s.t.Cleanup(func() { cancel(); <-done })
}

var keys struct {
	sync.Mutex
	n int
}

func newKey8() string {
	keys.Lock()
	defer keys.Unlock()
	keys.n++
	return "test-key-" + strconv.Itoa(keys.n)
}

// act sends a command with a new idempotency key.
func (p planned) act(c *client, status int, code, action string, body map[string]any) map[string]any {
	p.t.Helper()
	if body["reason"] == nil {
		body["reason"] = "test"
	}
	return c.expect(status, code, "POST", p.path+"/"+action, body, "Idempotency-Key", newKey8())
}

// until waits for the run to reach a state, or to wait for a gate.
func (p planned) until(state, gate string) map[string]any {
	p.t.Helper()
	return p.wait(state, gate, 10*time.Second)
}

func (p planned) wait(state, gate string, limit time.Duration) map[string]any {
	p.t.Helper()
	var run map[string]any
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); {
		run = p.expect(200, "", "GET", p.path, nil)["run"].(map[string]any)
		if run["state"] == state && run["needs_approval"] == gate {
			return run
		}
		time.Sleep(25 * time.Millisecond)
	}
	p.t.Fatalf("run is at %v waiting for %q, last error %v; want %s %q", run["state"], run["needs_approval"], run["last_error"], state, gate)
	return nil
}

func TestDryRunFromStartToEnd(t *testing.T) {
	s := newStack(t)
	s.work()
	admin := s.admin()
	operator, approver := s.withRole(admin, "operator", "operator"), s.withRole(admin, "approver", "approver")
	plan := admin.plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", "physical")
	if plan.expect(200, "", "GET", plan.path, nil)["run"] != nil {
		t.Error("a new plan already has a run")
	}

	plan.act(operator, 400, "invalid", "start", map[string]any{"mode": "x"})
	plan.act(operator, 409, "no_run", "abort", map[string]any{})
	plan.act(approver, 403, "forbidden", "start", map[string]any{"mode": "dry_run"})
	plan.act(operator, 202, "", "start", map[string]any{"mode": "dry_run"})
	plan.act(operator, 409, "run_active", "start", map[string]any{"mode": "dry_run"})

	run := plan.until("PREFLIGHT", "bootstrap")
	subject := run["subject"].(map[string]any)
	// Decision D3: approval names every database of the server.
	if databases := subject["databases"].([]any); len(databases) == 0 {
		t.Error("the approval names no databases")
	}
	if source := subject["source"].(map[string]any); source["system_identifier"] == "" || source["host"] == "" {
		t.Errorf("the approval does not identify the source: %v", source)
	}

	// What an active run relies on cannot change under it.
	saved := plan.expect(200, "", "GET", plan.path, nil)
	source := "/v1/connections/" + saved["source_id"].(string)
	plan.expect(409, "run_active", "PUT", source, connection(t, "source", "DBSHIFT_TEST_SOURCE", nil))
	plan.expect(409, "run_active", "DELETE", plan.path, map[string]any{"reason": "x"})

	approve := func(gate string) map[string]any {
		return map[string]any{"gate": gate, "plan_hash": run["plan_hash"]}
	}
	plan.act(operator, 403, "forbidden", "approve", approve("bootstrap"))
	token := admin.expect(201, "", "POST", "/v1/tokens", map[string]any{"name": "t", "role": "operator", "days": 1})["token"].(string)
	plan.act(s.script(token), 403, "forbidden", "approve", approve("bootstrap"))
	plan.act(approver, 409, "plan_changed", "approve", approve("cutover"))
	plan.act(approver, 409, "plan_changed", "approve", map[string]any{"gate": "bootstrap", "plan_hash": "x"})
	plan.act(approver, 202, "", "approve", approve("bootstrap"))
	plan.until("READY", "cutover")
	plan.act(approver, 202, "", "approve", approve("cutover"))
	run = plan.until("COMPLETED", "")

	for _, item := range run["steps"].([]any)[1:] {
		if step := item.(map[string]any); !strings.HasPrefix(step["detail"].(string), "Dry run: skipped") {
			t.Errorf("step is not marked as skipped: %v", step)
		}
	}
	if n := s.count("SELECT count(*) FROM dbshift.audit_log WHERE action = 'run.approve' AND outcome = 'success' AND actor_label = 'approver@test.invalid'"); n != 2 {
		t.Errorf("%d approvals audited", n)
	}
	plan.expect(200, "", "PUT", source, connection(t, "source", "DBSHIFT_TEST_SOURCE", nil))
	if strings.Contains(s.log.String(), os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD")) {
		t.Error("the log contains a database password")
	}
	plan.expect(204, "", "DELETE", plan.path, map[string]any{"reason": "done"})
}

func TestRunFailsOnBlockersAndCanBeAborted(t *testing.T) {
	s := newStack(t)
	s.work()
	admin := s.admin()
	plan := admin.plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", "logical", "gone")
	plan.act(admin, 409, "not_available", "start", map[string]any{"mode": "live"}) // logical
	plan.act(admin, 202, "", "start", map[string]any{"mode": "dry_run"})
	if run := plan.until("FAILED", ""); !strings.Contains(run["last_error"].(string), "blockers") {
		t.Errorf("last error %v", run["last_error"])
	}
	if plan.expect(200, "", "GET", plan.path, nil)["report"] == nil {
		t.Error("the failed run left no report")
	}

	// The purposes are taken, so reuse the connections for a second plan.
	saved := plan.expect(200, "", "GET", plan.path, nil)
	created := admin.expect(201, "", "POST", "/v1/migrations", map[string]any{
		"name": "good", "strategy": "physical", "source_id": saved["source_id"], "target_id": saved["target_id"],
	})
	good := planned{admin, "/v1/migrations/" + created["id"].(string)}
	good.act(admin, 202, "", "start", map[string]any{"mode": "live"})
	if run := good.until("FAILED", ""); !strings.Contains(run["last_error"].(string), "no agent address") {
		t.Errorf("last error %v", run["last_error"])
	}
	good.act(admin, 202, "", "start", map[string]any{"mode": "dry_run"})
	good.until("PREFLIGHT", "bootstrap")
	good.act(admin, 409, "wrong_state", "resume", map[string]any{})
	good.act(admin, 202, "", "abort", map[string]any{})
	good.until("ABORTED", "")
	good.act(admin, 409, "no_run", "abort", map[string]any{})
}

func TestRepeatedCommandsTakeEffectOnce(t *testing.T) {
	s := newStack(t) // no worker, so nothing moves
	admin := s.admin()
	plan := admin.plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", "physical")
	body := map[string]any{"mode": "dry_run", "reason": "go"}
	plan.expect(400, "idempotency_key", "POST", plan.path+"/start", body)

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if status, answer := admin.do("POST", plan.path+"/start", body, "Idempotency-Key", "same-key"); status != 202 {
				t.Errorf("%d %v", status, answer)
			}
		})
	}
	wg.Wait()
	for query, want := range map[string]int{
		"SELECT count(*) FROM dbshift.runs":                                 1,
		"SELECT count(*) FROM dbshift.events":                               1,
		"SELECT count(*) FROM dbshift.audit_log WHERE action = 'run.start'": 1,
	} {
		if n := s.count(query); n != want {
			t.Errorf("%s = %d, want %d", query, n, want)
		}
	}
	plan.expect(409, "key_reused", "POST", plan.path+"/abort", map[string]any{"reason": "x"}, "Idempotency-Key", "same-key")

	// A refused command does not use up its key, and keys are per person.
	plan.expect(409, "wrong_state", "POST", plan.path+"/resume", map[string]any{"reason": "x"}, "Idempotency-Key", "other-key")
	plan.expect(202, "", "POST", plan.path+"/abort", map[string]any{"reason": "x"}, "Idempotency-Key", "other-key")
	operator := s.withRole(admin, "operator", "operator")
	operator.expect(409, "run_active", "POST", plan.path+"/start", body, "Idempotency-Key", "same-key")
}

type streamed struct{ id, event, data string }

// stream reads events until ctx ends or n have arrived.
func (c *client) stream(ctx context.Context, path, lastID string, n int) (events []streamed) {
	c.t.Helper()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.url+path, nil)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		c.t.Fatalf("stream answered %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var current streamed
	for lines := bufio.NewScanner(resp.Body); len(events) < n && lines.Scan(); {
		name, value, _ := strings.Cut(lines.Text(), ": ")
		switch name {
		case "id":
			current.id = value
		case "event":
			current.event = value
		case "data":
			current.data = value
		case "":
			if current.event != "" {
				events = append(events, current)
			}
			current = streamed{}
		}
	}
	return events
}

func TestEventStreamReplaysWithoutGaps(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	plan := admin.plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", "physical")
	path := plan.path + "/events"
	admin.expect(400, "invalid", "GET", path+"?after=x", nil)
	s.browser().expect(401, "unauthenticated", "GET", path, nil)
	admin.expect(404, "not_found", "GET", "/v1/migrations/00000000-0000-4000-8000-000000000000/events", nil)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// Follow live, but drop the connection after every event.
	var got []streamed
	done := make(chan struct{})
	go func() {
		defer close(done)
		last := ""
		for len(got) == 0 || !strings.Contains(got[len(got)-1].data, `"ABORTED"`) {
			batch := admin.stream(ctx, path, last, 1)
			if ctx.Err() != nil {
				return
			}
			got = append(got, batch...)
			last = got[len(got)-1].id
		}
	}()
	s.work()
	plan.act(admin, 202, "", "start", map[string]any{"mode": "dry_run"})
	run := plan.until("PREFLIGHT", "bootstrap")
	plan.act(admin, 202, "", "approve", map[string]any{"gate": "bootstrap", "plan_hash": run["plan_hash"]})
	plan.until("READY", "cutover")
	plan.act(admin, 202, "", "abort", map[string]any{})
	plan.until("ABORTED", "")
	<-done

	run = plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any)
	want := run["events"].([]any)
	if len(got) != len(want) {
		t.Fatalf("streamed %d events, stored %d", len(got), len(want))
	}
	for i, event := range got {
		var data map[string]any
		if err := json.Unmarshal([]byte(event.data), &data); err != nil {
			t.Fatal(err)
		}
		if stored := want[i].(map[string]any); data["id"] != stored["id"] || event.event != "run" {
			t.Errorf("event %d is %v, stored %v", i, data["id"], stored["id"])
		}
	}

	// Once old events are deleted, a reader that missed some is told.
	s.exec("UPDATE dbshift.events SET created_at = now() - interval '2 days'")
	if err := metadata.NewStore(s.pool, nil).Prune(t.Context(), 24*time.Hour, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if first := admin.stream(ctx, path, got[0].id, 1); len(first) != 1 || first[0].event != "reset" {
		t.Errorf("after pruning: %+v", first)
	}
	upToDate, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer stop()
	if extra := admin.stream(upToDate, path, got[len(got)-1].id, 1); len(extra) != 0 {
		t.Errorf("a reader that missed nothing got %+v", extra)
	}
}

func (s *stack) exec(sql string) {
	s.t.Helper()
	if _, err := s.pool.Exec(s.t.Context(), sql); err != nil {
		s.t.Fatal(err)
	}
}
