//go:build integration

package integration

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/worker"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
	"github.com/saurabhraghuvanshii/dbshift/internal/workload"
)

// These tests replace the lab target's data for real. They share it, so they
// must not run in parallel, and each puts the original back.

type lab struct {
	*testing.T
	agents   *agent.Client
	original agent.Status
}

func newLab(t *testing.T) lab {
	t.Helper()
	policy, err := destination.Parse(os.Getenv("DBSHIFT_ALLOWED_DESTINATIONS"))
	if err != nil {
		t.Fatal(err)
	}
	l := lab{t, agents(policy), agent.Status{}}
	l.original = l.status()
	if l.original.Phase != agent.Idle {
		t.Fatalf("an earlier test left the target %s", l.original.Phase)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for ctx.Err() == nil {
			status, err := l.agents.Status(ctx, os.Getenv("DBSHIFT_TEST_AGENT"))
			if err == nil && status.Phase == agent.Idle && status.Running {
				break
			}
			if err == nil {
				_, _ = l.agents.Discard(ctx, os.Getenv("DBSHIFT_TEST_AGENT"), agent.DiscardRequest{RunID: status.RunID, Token: 1 << 40})
			}
			time.Sleep(200 * time.Millisecond)
		}
		source := connect(t, superuser(t, "DBSHIFT_TEST_SOURCE"))
		exec1Background(t, source, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name LIKE 'dbshift%'")
		exec1Background(t, source, "DROP DATABASE IF EXISTS "+workload.Database+" WITH (FORCE)")
		exec1Background(t, source, "DROP DATABASE IF EXISTS bulk WITH (FORCE)")
	})
	return l
}

func (l lab) status() agent.Status {
	l.Helper()
	status, err := l.agents.Status(l.Context(), os.Getenv("DBSHIFT_TEST_AGENT"))
	if err != nil {
		l.Fatal(err)
	}
	return status
}

// bulk makes the copy take long enough to be interrupted.
func (l lab) bulk() {
	l.Helper()
	exec1(l.T, connect(l.T, superuser(l.T, "DBSHIFT_TEST_SOURCE")), "CREATE DATABASE bulk")
	conn := connect(l.T, strings.Replace(superuser(l.T, "DBSHIFT_TEST_SOURCE"), "/postgres?", "/bulk?", 1))
	exec1(l.T, conn, "CREATE TABLE filler AS SELECT n, repeat(md5(n::text), 30) AS text FROM generate_series(1, 400000) n")
}

func (l lab) until(phase agent.Phase) {
	l.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		status, err := l.agents.Status(l.Context(), os.Getenv("DBSHIFT_TEST_AGENT"))
		if err == nil && status.Phase == phase {
			return
		}
	}
	l.Fatalf("the agent never was %s: %+v", phase, l.status())
}

func (l lab) docker(args ...string) string {
	l.Helper()
	out, err := exec.CommandContext(l.Context(), "docker", args...).CombinedOutput()
	if err != nil {
		l.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func container(service string) string {
	return os.Getenv("DBSHIFT_TEST_PROJECT") + "-" + service + "-1"
}

func (l lab) slots() (n int) {
	l.Helper()
	err := connect(l.T, superuser(l.T, "DBSHIFT_TEST_SOURCE")).QueryRow(l.Context(), "SELECT count(*) FROM pg_replication_slots").Scan(&n)
	if err != nil {
		l.Fatal(err)
	}
	return n
}

// assertRestored checks that nothing of the run is left on either server.
func (l lab) assertRestored() {
	l.Helper()
	now := l.status()
	if now.Phase != agent.Idle || now.SystemIdentifier != l.original.SystemIdentifier || !now.Running || now.Problem != "" {
		l.Errorf("the original is not back: %+v", now)
	}
	if n := l.slots(); n != 0 {
		l.Errorf("%d slots left on the source", n)
	}
	left := l.docker("exec", container("lab-target"), "sh", "-c", `ls -d "$PGDATA".* /var/lib/postgresql/dbshift-agent/source* 2>/dev/null || true`)
	if left != "" {
		l.Errorf("left on the target: %s", left)
	}
}

// livePlan is a plan whose target has an agent.
func (c *client) livePlan(sourceVar string) planned {
	c.t.Helper()
	replication := map[string]string{"DBSHIFT_TEST_SOURCE": "lab-source:5432"}[sourceVar]
	source := c.expect(201, "", "POST", "/v1/connections", connection(c.t, "source", sourceVar, map[string]any{"replication_address": replication}))
	target := c.expect(201, "", "POST", "/v1/connections", connection(c.t, "target", "DBSHIFT_TEST_TARGET",
		map[string]any{"purpose": "target", "agent_address": os.Getenv("DBSHIFT_TEST_AGENT")}))
	created := c.expect(201, "", "POST", "/v1/migrations", map[string]any{
		"name": "live", "strategy": "physical", "source_id": source["id"], "target_id": target["id"],
	})
	return planned{c, "/v1/migrations/" + created["id"].(string)}
}

func (p planned) startLive() {
	p.t.Helper()
	p.act(p.client, 202, "", "start", map[string]any{"mode": "live"})
	run := p.wait("PREFLIGHT", "bootstrap", time.Minute)
	p.act(p.client, 202, "", "approve", map[string]any{"gate": "bootstrap", "plan_hash": run["plan_hash"]})
}

// writing runs the workload until stop is called, which returns the ledger.
func (l lab) writing(seed uint64) (stop func() map[string]workload.Outcome) {
	l.Helper()
	return writing(l.T, superuser(l.T, "DBSHIFT_TEST_SOURCE"), seed)
}

func writing(l *testing.T, url string, seed uint64) (stop func() map[string]workload.Outcome) {
	l.Helper()
	path := filepath.Join(l.TempDir(), "ledger.jsonl")
	ledger, err := workload.OpenLedger(path)
	if err != nil {
		l.Fatal(err)
	}
	ctx, cancel := context.WithCancel(l.Context())
	done := make(chan error, 1)
	go func() {
		done <- workload.Run(ctx, workload.Options{URL: url, Seed: seed, Writers: 4, Pause: 2 * time.Millisecond}, ledger)
	}()
	l.Cleanup(cancel)
	return func() map[string]workload.Outcome {
		l.Helper()
		cancel()
		if err := <-done; err != nil {
			l.Fatal(err)
		}
		if err := ledger.Close(); err != nil {
			l.Fatal(err)
		}
		outcomes, err := workload.ReadLedger(path)
		if err != nil {
			l.Fatal(err)
		}
		return outcomes
	}
}

// compare waits for the target to catch up and runs the lost-write checker.
func (l lab) compare(outcomes map[string]workload.Outcome) workload.Report {
	l.Helper()
	return compare(l.T, outcomes)
}

func compare(l *testing.T, outcomes map[string]workload.Outcome) workload.Report {
	l.Helper()
	ctx, cancel := context.WithTimeout(l.Context(), time.Minute)
	defer cancel()
	source, err := workload.Connect(ctx, superuser(l, "DBSHIFT_TEST_SOURCE"), workload.Database)
	if err != nil {
		l.Fatal(err)
	}
	defer func() { _ = source.Close(context.Background()) }()
	target, err := workload.Connect(ctx, superuser(l, "DBSHIFT_TEST_TARGET"), workload.Database)
	if err != nil {
		l.Fatal(err)
	}
	defer func() { _ = target.Close(context.Background()) }()
	if err := workload.WaitForReplay(ctx, source, target); err != nil {
		l.Fatal(err)
	}
	report, err := workload.Check(ctx, target, outcomes)
	if err != nil {
		l.Fatal(err)
	}
	return report
}

// streaming waits until the API reports a healthy, connected standby.
func (p planned) streaming() map[string]any {
	p.t.Helper()
	var m map[string]any
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		m = p.expect(200, "", "GET", p.path+"/replication", nil)
		source, _ := m["source"].(map[string]any)
		if source == nil || m["target"] == nil || m["problem"] != "" {
			continue
		}
		if sender, _ := source["sender"].(map[string]any); sender != nil && sender["state"] == "streaming" {
			return m
		}
	}
	p.t.Fatalf("never streaming: %v", m)
	return nil
}

func TestLiveReplicationSurvivesRestarts(t *testing.T) {
	l, s := newLab(t), newStack(t)
	s.work()
	admin := s.admin()
	stopWriting := l.writing(1)
	plan := admin.livePlan("DBSHIFT_TEST_SOURCE")
	plan.expect(409, "no_replication", "GET", plan.path+"/replication", nil)
	plan.startLive()
	run := plan.wait("READY", "cutover", 2*time.Minute)

	measured := plan.streaming()
	source, target := measured["source"].(map[string]any), measured["target"].(map[string]any)
	if source["system_identifier"] != target["system_identifier"] || source["timeline"] != target["timeline"] || target["in_recovery"] != true {
		t.Errorf("not a pair: %v", measured)
	}
	if slot := source["slot"].(map[string]any); slot["active"] != true || slot["wal_status"] != "reserved" {
		t.Errorf("slot %v", slot)
	}

	// Cutover does not exist yet, and nothing else may touch this target.
	plan.act(admin, 409, "not_available", "approve", map[string]any{"gate": "cutover", "plan_hash": run["plan_hash"]})
	saved := plan.expect(200, "", "GET", plan.path, nil)
	second := admin.expect(201, "", "POST", "/v1/migrations", map[string]any{
		"name": "second", "strategy": "physical", "source_id": saved["source_id"], "target_id": saved["target_id"],
	})
	planned{admin, "/v1/migrations/" + second["id"].(string)}.act(admin, 409, "target_busy", "start", map[string]any{"mode": "live"})

	// Writes go on while each server restarts.
	l.docker("restart", container("lab-target"))
	plan.streaming()
	l.docker("restart", container("lab-source"))
	time.Sleep(3 * time.Second) // longer than a measurement is kept
	plan.streaming()
	time.Sleep(2 * time.Second)

	outcomes := stopWriting()
	report := l.compare(outcomes)
	t.Logf("%d acknowledged, %d rejected, %d unknown of which %d exist", report.Acknowledged, report.Rejected, report.Unknown, report.UnknownPresent)
	if !report.OK() || report.Acknowledged < 500 {
		t.Errorf("%+v", report)
	}

	// Drop one acknowledged write behind the workload's back.
	var victim string
	for id, outcome := range outcomes {
		if outcome == workload.Acknowledged {
			victim = id
			break
		}
	}
	conn := connect(t, strings.Replace(superuser(t, "DBSHIFT_TEST_SOURCE"), "/postgres?", "/"+workload.Database+"?", 1))
	exec1(t, conn, "DELETE FROM operations WHERE id = '"+victim+"'")
	if report := l.compare(outcomes); report.OK() || len(report.Lost) != 1 || report.Lost[0] != victim {
		t.Errorf("a dropped write was not detected: %+v", report)
	}

	plan.act(admin, 202, "", "abort", map[string]any{})
	plan.wait("ABORTED", "", time.Minute)
	l.assertRestored()
	password := os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD")
	for name, log := range map[string]string{"control plane": s.log.String(), "agent": l.docker("logs", container("lab-target")), "source": l.docker("logs", container("lab-source"))} {
		if strings.Contains(log, password) {
			t.Errorf("the %s log contains the password", name)
		}
	}
}

// crashingLiveWorker is the body of a child process with the real steps.
func crashingLiveWorker(ctx context.Context, pool *pgxpool.Pool, hook func(string, workflow.State)) {
	scanner, err := newScanner(pool)
	if err != nil {
		panic(err)
	}
	cfg := workerConfig(scanner)
	cfg.Log, cfg.Lease, cfg.Hook = slog.New(slog.DiscardHandler), 2*time.Second, hook
	worker.New(cfg).Run(ctx)
}

func (s *stack) crashing(at string) *exec.Cmd {
	s.t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "DBSHIFT_CRASH_AT="+at, "DBSHIFT_CRASH_METADATA="+s.pool.Config().ConnString(), "DBSHIFT_CRASH_WORLD=")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

func assertKilled(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	timer := time.AfterFunc(2*time.Minute, func() { _ = cmd.Process.Signal(syscall.SIGTERM) })
	defer timer.Stop()
	_ = cmd.Wait()
	if status := cmd.ProcessState.Sys().(syscall.WaitStatus); !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the worker was not killed: %v", cmd.ProcessState)
	}
}

func TestKilledWorkerResumesWithoutASecondCopy(t *testing.T) {
	for _, at := range []string{"begun BOOTSTRAP", "during BOOTSTRAP", "returned BOOTSTRAP", "begun SYNCING", "returned READY"} {
		t.Run(at, func(t *testing.T) {
			l, s := newLab(t), newStack(t)
			l.bulk()
			child := s.crashing(at)
			plan := s.admin().livePlan("DBSHIFT_TEST_SOURCE")
			plan.startLive()
			if at == "during BOOTSTRAP" {
				l.until(agent.Copying)
				_ = child.Process.Kill()
			}
			assertKilled(t, child)
			s.work()
			plan.wait("READY", "cutover", 2*time.Minute)
			plan.streaming()
			run := plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any)["id"].(string)
			copies := 0
			for line := range strings.Lines(l.docker("logs", container("lab-target"))) {
				if strings.Contains(line, `"copy begins"`) && strings.Contains(line, run) {
					copies++
				}
			}
			if copies != 1 || l.slots() != 1 {
				t.Errorf("%d copies, %d slots", copies, l.slots())
			}
			plan.act(plan.client, 202, "", "abort", map[string]any{})
			plan.wait("ABORTED", "", time.Minute)
			l.assertRestored()
		})
	}
}

func TestTargetCrashDuringCopyStartsOver(t *testing.T) {
	l, s := newLab(t), newStack(t)
	l.bulk()
	s.work()
	plan := s.admin().livePlan("DBSHIFT_TEST_SOURCE")
	plan.startLive()
	l.until(agent.Copying)
	l.docker("kill", container("lab-target"))
	l.docker("start", container("lab-target"))
	plan.wait("READY", "cutover", 2*time.Minute)
	plan.streaming()
	events := plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any)["events"].([]any)
	retried := false
	for _, event := range events {
		retried = retried || strings.Contains(event.(map[string]any)["message"].(string), "restarted during the copy")
	}
	if !retried {
		t.Errorf("the interrupted copy was not reported: %v", events)
	}
	plan.act(plan.client, 202, "", "abort", map[string]any{})
	plan.wait("ABORTED", "", time.Minute)
	l.assertRestored()
}

func TestAbortDuringCopy(t *testing.T) {
	l, s := newLab(t), newStack(t)
	l.bulk()
	s.work()
	plan := s.admin().livePlan("DBSHIFT_TEST_SOURCE")
	plan.startLive()
	l.until(agent.Copying)
	plan.act(plan.client, 202, "", "abort", map[string]any{})
	plan.wait("ABORTED", "", time.Minute)
	l.assertRestored()
}

func TestAbortThatCannotCleanUpNeedsForce(t *testing.T) {
	l, s := newLab(t), newStack(t)
	s.work()
	plan := s.admin().livePlan("DBSHIFT_TEST_SOURCE")
	plan.startLive()
	plan.wait("READY", "cutover", 2*time.Minute)
	plan.act(plan.client, 409, "wrong_state", "abort", map[string]any{"force": true})
	l.docker("stop", container("lab-target"))
	defer l.docker("start", container("lab-target"))
	plan.act(plan.client, 202, "", "abort", map[string]any{})
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		run := plan.expect(200, "", "GET", plan.path, nil)["run"].(map[string]any)
		if run["last_error"] != "" {
			if run["state"] != "READY" || run["abort_requested"] != true {
				t.Errorf("an abort that cannot clean up went to %v", run["state"])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the abort never reported a problem")
		}
	}
	plan.act(plan.client, 202, "", "abort", map[string]any{"force": true})
	run := plan.wait("ABORTED", "", time.Minute)
	if !strings.Contains(run["last_error"].(string), "without cleaning up") {
		t.Errorf("last error %v", run["last_error"])
	}
	// The source is freed even though the target is gone.
	if n := l.slots(); n != 0 {
		t.Errorf("%d slots left", n)
	}
}

func TestOtherVersionsAreNeverCopied(t *testing.T) {
	l, s := newLab(t), newStack(t)
	s.work()
	for _, version := range []string{"DBSHIFT_TEST_PG17", "DBSHIFT_TEST_PG19"} {
		admin := s.admin()
		plan := admin.livePlan(version)
		plan.act(admin, 202, "", "start", map[string]any{"mode": "live"})
		plan.wait("FAILED", "", time.Minute)
		saved := plan.expect(200, "", "GET", plan.path, nil)
		blocked := false
		for _, check := range saved["report"].(map[string]any)["checks"].([]any) {
			check := check.(map[string]any)
			blocked = blocked || check["id"] == "version_match" && check["status"] == "blocker"
		}
		if !blocked {
			t.Errorf("%s: not blocked for its version", version)
		}
		plan.expect(204, "", "DELETE", plan.path, map[string]any{"reason": "x"})
		for _, end := range []string{"source_id", "target_id"} {
			admin.expect(204, "", "DELETE", "/v1/connections/"+saved[end].(string), map[string]any{"reason": "x"})
		}
	}
	l.assertRestored()
}

func TestAgentRefusesWrongCommands(t *testing.T) {
	l := newLab(t)
	address := os.Getenv("DBSHIFT_TEST_AGENT")
	const run = "00000000-0000-4000-8000-000000000001"
	good := agent.CopyRequest{
		RunID: run, Token: 5, TargetSystem: l.original.SystemIdentifier, SourceSystem: "1", SourceMajor: l.original.Major, Slot: "dbshift_x",
		Source: agent.Source{Host: "lab-source", Port: 5432, Username: "dbshift", TLSMode: "verify-full", CACert: labCA(t)}, Password: "x",
	}
	for name, change := range map[string]func(*agent.CopyRequest){
		"other target":  func(r *agent.CopyRequest) { r.TargetSystem = "1" },
		"other version": func(r *agent.CopyRequest) { r.SourceMajor-- },
		"slot name":     func(r *agent.CopyRequest) { r.Slot = "x'; --" },
		"line feed":     func(r *agent.CopyRequest) { r.Source.Host = "a\nb" },
		"no encryption": func(r *agent.CopyRequest) { r.Source.TLSMode = "disable" },
		"no token":      func(r *agent.CopyRequest) { r.Token = 0 },
		"run":           func(r *agent.CopyRequest) { r.RunID = "../x" },
	} {
		request := good
		change(&request)
		assertRefused(t, name, func() error { _, err := l.agents.Copy(t.Context(), address, request); return err })
	}
	// An abort outranks the workers before it, even if nothing had begun.
	if _, err := l.agents.Discard(t.Context(), address, agent.DiscardRequest{RunID: run, Token: 6}); err != nil {
		t.Fatal(err)
	}
	assertRefused(t, "old token", func() error { _, err := l.agents.Copy(t.Context(), address, good); return err })

	// Only the control plane's certificate opens the door.
	files := l.agents.Files
	impostors := map[string]agent.Files{
		"agent's certificate": {CA: files.CA, Cert: filepath.Join(filepath.Dir(files.CA), "agent/agent.crt"), Key: filepath.Join(filepath.Dir(files.CA), "agent/agent.key")},
		"other CA":            {CA: files.CA, Cert: filepath.Join(os.Getenv("DBSHIFT_LAB_TLS_DIR"), "server.crt"), Key: filepath.Join(os.Getenv("DBSHIFT_LAB_TLS_DIR"), "server.key")},
	}
	for name, with := range impostors {
		client := agent.Client{Policy: l.agents.Policy, Files: with}
		if _, err := client.Status(t.Context(), address); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	l.assertRestored()
}

func assertRefused(t *testing.T, name string, call func() error) {
	t.Helper()
	err, ok := call().(*agent.Error)
	if !ok || !err.Refused {
		t.Errorf("%s: %v", name, err)
	}
}

func TestCheckerSeesEveryKindOfDamage(t *testing.T) {
	newLab(t)
	url := superuser(t, "DBSHIFT_TEST_SOURCE")
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	ledger, err := workload.OpenLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := workload.Run(t.Context(), workload.Options{URL: url, Seed: 7, Writers: 2, Operations: 50}, ledger); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	outcomes, err := workload.ReadLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	outcomes["7-0-3"] = workload.Rejected // it exists, so this must be noticed
	conn := connect(t, strings.Replace(url, "/postgres?", "/"+workload.Database+"?", 1))
	check := func() workload.Report {
		t.Helper()
		report, err := workload.Check(t.Context(), conn, outcomes)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	if r := check(); len(r.Unexpected) != 1 || len(r.Lost)+len(r.Changed)+len(r.WrongBalances) != 0 || r.Acknowledged != 99 {
		t.Errorf("rejected but present: %+v", r)
	}
	outcomes["7-0-3"] = workload.Acknowledged
	if !check().OK() {
		t.Errorf("undamaged: %+v", check())
	}
	for name, test := range map[string]struct {
		damage string
		seen   func(workload.Report) int
	}{
		"lost row":     {"DELETE FROM operations WHERE id = '7-1-9'", func(r workload.Report) int { return len(r.Lost) }},
		"lost update":  {"UPDATE accounts SET balance = balance + 1 WHERE id = 3", func(r workload.Report) int { return len(r.WrongBalances) }},
		"changed row":  {"UPDATE operations SET payload = 'x' WHERE id = '7-1-9'", func(r workload.Report) int { return len(r.Changed) }},
		"extra row":    {"INSERT INTO operations VALUES ('7-9-9', 1, 0, 'x')", func(r workload.Report) int { return len(r.Unexpected) }},
		"lost account": {"DELETE FROM accounts WHERE id = 3", func(r workload.Report) int { return len(r.WrongBalances) }},
	} {
		exec1(t, conn, test.damage)
		if r := check(); r.OK() || test.seen(r) != 1 {
			t.Errorf("%s: %+v", name, r)
		}
		exec1(t, conn, "TRUNCATE operations, accounts")
		if err := workload.Prepare(t.Context(), url); err != nil {
			t.Fatal(err)
		}
		for writer := range 2 {
			for n := range 50 {
				if got := workload.Apply(t.Context(), conn, workload.Generate(7, writer, n)); got != workload.Acknowledged {
					t.Fatal(got)
				}
			}
		}
	}
}
