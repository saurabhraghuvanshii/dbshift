//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
	"github.com/saurabhraghuvanshii/dbshift/internal/worker"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// These tests kill real worker processes. The steps are made up, but their
// effects are not: each one inserts a row in a separate database, standing in
// for the source, target and gateway. Nothing there prevents a duplicate, so
// a step that wrongly takes effect twice is seen.

const testLease = 400 * time.Millisecond

type effectStep struct {
	world *pgxpool.Pool
	// mode changes how the step behaves: "", "forgetful" or "unsure".
	mode string
}

func (e effectStep) Run(ctx context.Context, op worker.Op) (worker.Outcome, error) {
	// A worker that was replaced must be refused by the outside system.
	tag, err := e.world.Exec(ctx, `
		WITH fence AS (UPDATE fence SET token = $3 WHERE token <= $3 RETURNING token)
		INSERT INTO effects (key, state, token) SELECT $1, $2, token FROM fence`, op.Key, op.State, op.Token)
	if err != nil {
		return worker.Outcome{}, err
	}
	if tag.RowsAffected() == 0 {
		return worker.Outcome{}, errors.New("refused: token is out of date")
	}
	return e.outcome(op), nil
}

func (e effectStep) outcome(op worker.Op) worker.Outcome {
	out := worker.Outcome{Detail: "did " + string(op.State)}
	if op.State == workflow.Preflight {
		out.Subject = &workflow.Subject{RunID: op.RunID, Mode: workflow.DryRun}
	}
	return out
}

func (e effectStep) Reconcile(ctx context.Context, op worker.Op) (worker.Finding, worker.Outcome, error) {
	switch e.mode {
	case "forgetful": // wrong on purpose
		return worker.NotDone, worker.Outcome{}, nil
	case "unsure":
		return worker.Unknown, worker.Outcome{}, nil
	}
	// Waits for a write of the earlier worker that is under way, and has later
	// ones refused. Otherwise one could still arrive after this looked.
	if _, err := e.world.Exec(ctx, "UPDATE fence SET token = greatest(token, $1)", op.Token); err != nil {
		return worker.NotDone, worker.Outcome{}, err
	}
	var done bool
	err := e.world.QueryRow(ctx, "SELECT EXISTS (SELECT FROM effects WHERE key = $1)", op.Key).Scan(&done)
	if err != nil || !done {
		return worker.NotDone, worker.Outcome{}, err
	}
	return worker.Done, e.outcome(op), nil
}

func newTestEngine(store *metadata.Store, step worker.Step, hook func(string, workflow.State)) *worker.Engine {
	steps := map[workflow.State]worker.Step{}
	for _, state := range workflow.Working() {
		steps[state] = step
	}
	return worker.New(worker.Config{
		Log: slog.New(slog.DiscardHandler), Store: store, Steps: worker.Steps{{Mode: workflow.DryRun, Strategy: preflight.Physical}: steps},
		Lease: testLease, Poll: 10 * time.Millisecond, Backoff: func(int) time.Duration { return 10 * time.Millisecond }, Hook: hook,
	})
}

// crashingWorker is the body of the child process. It stops itself with
// DBSHIFT_CRASH_SIGNAL at DBSHIFT_CRASH_AT, which is "point STATE".
func crashingWorker() {
	ctx := context.Background()
	open := func(name string) *pgxpool.Pool {
		pool, err := pgxpool.New(ctx, os.Getenv(name))
		if err != nil {
			panic(err)
		}
		return pool
	}
	signal := syscall.SIGKILL
	if os.Getenv("DBSHIFT_CRASH_SIGNAL") == "stop" {
		signal = syscall.SIGSTOP
	}
	var once atomic.Bool
	hook := func(point string, state workflow.State) {
		if point+" "+string(state) == os.Getenv("DBSHIFT_CRASH_AT") && once.CompareAndSwap(false, true) {
			_ = syscall.Kill(os.Getpid(), signal)
			time.Sleep(50 * time.Millisecond) // the signal may arrive a moment later
		}
	}
	if os.Getenv("DBSHIFT_CRASH_WORLD") == "" {
		crashingLiveWorker(ctx, open("DBSHIFT_CRASH_METADATA"), hook)
		return
	}
	newTestEngine(metadata.NewStore(open("DBSHIFT_CRASH_METADATA"), nil), effectStep{open("DBSHIFT_CRASH_WORLD"), ""}, hook).Run(ctx)
}

type crashStack struct {
	t                     *testing.T
	metadataURL, worldURL string
	pool, world           *pgxpool.Pool
	store                 *metadata.Store
	approver              auth.Principal
	migration             string
	commands              int
}

func newCrashStack(t *testing.T) *crashStack {
	t.Helper()
	s := &crashStack{t: t, metadataURL: newDatabase(t), worldURL: newDatabase(t)}
	migrations, err := metadata.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := metadata.Migrate(t.Context(), connect(t, s.metadataURL), migrations); err != nil {
		t.Fatal(err)
	}
	open := func(url string) *pgxpool.Pool {
		pool, err := pgxpool.New(t.Context(), url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	s.pool, s.world = open(s.metadataURL), open(s.worldURL)
	box, err := secret.NewBox(os.Getenv("DBSHIFT_SECRET_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	s.store = metadata.NewStore(s.pool, box)
	s.exec(s.world, "CREATE TABLE effects (id bigint GENERATED ALWAYS AS IDENTITY, key text NOT NULL, state text NOT NULL, token bigint NOT NULL)")
	s.exec(s.world, "CREATE TABLE fence AS SELECT 0::bigint AS token")
	s.exec(s.pool, `
		WITH u AS (INSERT INTO dbshift.users (issuer, subject) VALUES ('test', 'approver') RETURNING id)
		INSERT INTO dbshift.role_assignments (user_id, role) SELECT id, 'approver' FROM u`)
	s.approver = auth.Principal{Kind: auth.KindUser, ID: s.text("SELECT id::text FROM dbshift.users"), Label: "approver"}
	// The connections are never used.
	s.exec(s.pool, `
		WITH s AS (INSERT INTO dbshift.secrets (id, key_id, sealed) SELECT gen_random_uuid(), '', '' FROM generate_series(1, 2) RETURNING id),
		n AS (SELECT id, row_number() OVER () AS i FROM s)
		INSERT INTO dbshift.connections (name, purpose, adapter, host, port, database, username, tls_mode, secret_id, discovery)
		SELECT 'c' || i, CASE i WHEN 1 THEN 'source' ELSE 'target' END, 'x', 'x', 1, 'x', 'x', 'disable', id, '{}' FROM n`)
	s.migration = s.text(`
		INSERT INTO dbshift.migrations (name, strategy, source_id, target_id, databases)
		SELECT 'm', 'physical', s.id, t.id, '{}' FROM dbshift.connections s, dbshift.connections t
		WHERE s.purpose = 'source' AND t.purpose = 'target' RETURNING id::text`)
	if err := s.store.StartRun(t.Context(), s.command(), workflow.DryRun); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *crashStack) exec(pool *pgxpool.Pool, sql string, args ...any) {
	s.t.Helper()
	if _, err := pool.Exec(s.t.Context(), sql, args...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *crashStack) text(sql string, args ...any) (out string) {
	s.t.Helper()
	if err := s.pool.QueryRow(s.t.Context(), sql, args...).Scan(&out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *crashStack) command() metadata.Command {
	s.commands++
	return metadata.Command{Actor: s.approver, MigrationID: s.migration, Key: fmt.Sprintf("key-%d", s.commands), RequestHash: []byte("x"), Reason: "test"}
}

func (s *crashStack) run() *metadata.Run {
	s.t.Helper()
	run, err := s.store.LatestRun(s.t.Context(), s.migration)
	if err != nil {
		s.t.Fatal(err)
	}
	return run
}

// waitFor approves whatever is needed until done says so.
func (s *crashStack) waitFor(what string, done func(*metadata.Run) bool) *metadata.Run {
	s.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		run := s.run()
		if done(run) {
			return run
		}
		if run.NeedsApproval != "" && s.text("SELECT count(*)::text FROM dbshift.approvals WHERE used_at IS NULL") == "0" {
			err := s.store.ApproveRun(s.t.Context(), s.command(), run.NeedsApproval, run.PlanHash)
			if err != nil && !errors.Is(err, metadata.ErrWrongState) && !errors.Is(err, metadata.ErrPlanChanged) {
				s.t.Fatal(err)
			}
		}
	}
	run := s.run()
	s.t.Fatalf("no %s; run is at %s, waiting for %q, last error %q", what, run.State, run.NeedsApproval, run.LastError)
	return nil
}

// work runs a healthy worker in this process until the test ends.
func (s *crashStack) work(mode string) {
	ctx, cancel := context.WithCancel(s.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		newTestEngine(s.store, effectStep{s.world, mode}, nil).Run(ctx)
	}()
	s.t.Cleanup(func() { cancel(); <-done })
}

// child starts a worker process that crashes or freezes at the given point.
func (s *crashStack) child(at, signal string) *exec.Cmd {
	s.t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "DBSHIFT_CRASH_AT="+at, "DBSHIFT_CRASH_SIGNAL="+signal,
		"DBSHIFT_CRASH_METADATA="+s.metadataURL, "DBSHIFT_CRASH_WORLD="+s.worldURL)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

// waitForSignal approves gates until the child is killed or stopped.
func (s *crashStack) waitForSignal(cmd *exec.Cmd, stopped bool) {
	s.t.Helper()
	s.waitFor("signal", func(*metadata.Run) bool {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(cmd.Process.Pid, &status, syscall.WNOHANG|syscall.WUNTRACED, nil)
		if err != nil {
			s.t.Fatal(err)
		}
		if pid == 0 {
			return false
		}
		if stopped && status.Stopped() || !stopped && status.Signaled() && status.Signal() == syscall.SIGKILL {
			return true
		}
		s.t.Fatalf("worker ended unexpectedly: %v", status)
		return false
	})
}

// effects returns how often each state's step took effect.
func (s *crashStack) effects() map[workflow.State]int {
	s.t.Helper()
	rows, err := s.world.Query(s.t.Context(), "SELECT state, count(*) FROM effects GROUP BY state")
	if err != nil {
		s.t.Fatal(err)
	}
	out := map[workflow.State]int{}
	var state workflow.State
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&state, &n}, func() error { out[state] = n; return nil }); err != nil {
		s.t.Fatal(err)
	}
	return out
}

func completed(r *metadata.Run) bool { return r.State == workflow.Completed }

// assertOnce checks that the run completed, every step took effect once, and
// the outbox tells the same story in order.
func (s *crashStack) assertOnce() {
	s.t.Helper()
	effects := s.effects()
	for _, state := range workflow.Working() {
		if effects[state] != 1 {
			s.t.Errorf("%s took effect %d times", state, effects[state])
		}
	}
	events, _, err := s.store.Events(s.t.Context(), s.migration, 0, 1000)
	if err != nil {
		s.t.Fatal(err)
	}
	var states []workflow.State
	for _, event := range events {
		if event.Kind == "state" {
			states = append(states, event.State)
		}
	}
	if want := append(workflow.Working()[1:], workflow.Completed); !slices.Equal(states, want) {
		s.t.Errorf("events say the run went through %v", states)
	}
	if n := s.text("SELECT count(*)::text FROM dbshift.audit_log WHERE action = 'run.state'"); n != fmt.Sprint(len(workflow.Working())) {
		s.t.Errorf("%s transitions audited", n)
	}
	if n := s.text("SELECT count(*)::text FROM dbshift.approvals WHERE used_at IS NOT NULL"); n != "2" {
		s.t.Errorf("%s approvals used, want 2", n)
	}
}

func TestCrashAtEveryTransition(t *testing.T) {
	// claimed: leased, nothing recorded. begun: recorded as begun, no effect.
	// returned: took effect, not recorded. recorded: the run has moved on.
	slots := make(chan struct{}, 6) // the test server allows 100 connections
	for _, state := range workflow.Working() {
		points := []string{"claimed", "begun", "returned", "recorded"}
		if state.Next().GateBefore() != workflow.NoGate {
			points = append(points, "approved") // about to spend the approval
		}
		for _, point := range points {
			t.Run(point+" "+string(state), func(t *testing.T) {
				t.Parallel()
				slots <- struct{}{}
				t.Cleanup(func() { <-slots })
				s := newCrashStack(t)
				s.waitForSignal(s.child(point+" "+string(state), "kill"), false)
				s.work("")
				s.waitFor("completion", completed)
				s.assertOnce()
			})
		}
	}
}

// If this fails, the test above proves nothing.
func TestDuplicateEffectsWouldBeSeen(t *testing.T) {
	s := newCrashStack(t)
	s.waitForSignal(s.child("returned PROMOTING", "kill"), false)
	s.work("forgetful")
	s.waitFor("completion", completed)
	if n := s.effects()[workflow.Promoting]; n < 2 { // more if the database stalls and a worker is replaced
		t.Errorf("a step that forgets its effects ran %d times, want at least 2", n)
	}
}

// A live run that waits is looked at again and again. An approval that arrives
// meanwhile must not have to wait for the next look.
func TestApprovalDuringAWatchIsUsedAtOnce(t *testing.T) {
	s := newCrashStack(t)
	s.waitForSignal(s.child("recorded READY", "kill"), false)
	s.exec(s.pool, "UPDATE dbshift.runs SET mode = 'live'")
	s.exec(s.pool, "UPDATE dbshift.approvals SET expires_at = now()") // waitForSignal may have approved already
	claim, err := s.store.ClaimRun(t.Context(), "watcher", time.Minute)
	if err != nil || claim == nil || claim.State != workflow.Ready || claim.Approved {
		t.Fatalf("claim %+v, %v", claim, err)
	}
	run := s.run()
	if err := s.store.ApproveRun(t.Context(), s.command(), run.NeedsApproval, run.PlanHash); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Rest(t.Context(), claim.Lease, time.Hour); err != nil {
		t.Fatal(err)
	}
	if claim, err = s.store.ClaimRun(t.Context(), "watcher", time.Minute); err != nil || claim == nil || !claim.Approved {
		t.Fatalf("claim after the approval %+v, %v", claim, err)
	}
	if err := s.store.Rest(t.Context(), claim.Lease, 0); err != nil {
		t.Fatal(err)
	}
}

func TestUncertainOutcomeNeedsAPerson(t *testing.T) {
	s := newCrashStack(t)
	s.waitForSignal(s.child("returned PROMOTING", "kill"), false)
	s.work("unsure")
	stopped := func(r *metadata.Run) bool { return r.State == workflow.NeedsIntervention }
	run := s.waitFor("intervention", stopped)
	if run.ResumeState != workflow.Promoting || run.CanAbort {
		t.Errorf("resume state %s, can abort %v", run.ResumeState, run.CanAbort)
	}
	if err := s.store.AbortRun(t.Context(), s.command(), false); !errors.Is(err, metadata.ErrWrongState) {
		t.Errorf("abort during promotion: %v", err)
	}
	if err := s.store.ResumeRun(t.Context(), s.command()); err != nil {
		t.Fatal(err)
	}
	if run := s.run(); run.NeedsApproval != workflow.CutoverGate {
		t.Errorf("resumed without asking for approval: %q", run.NeedsApproval)
	}
	s.waitFor("second intervention", stopped)
	if n := s.effects()[workflow.Promoting]; n != 1 {
		t.Errorf("promoted %d times", n)
	}
}

func TestFrozenWorkerCannotInterfere(t *testing.T) {
	for _, at := range []string{"begun FENCING", "returned FENCING"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			s := newCrashStack(t)
			frozen := s.child(at, "stop")
			s.waitForSignal(frozen, true)
			s.work("")
			s.waitFor("completion", completed)
			// It wakes up believing it still owns the run.
			if err := frozen.Process.Signal(syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			s.assertOnce()
		})
	}
}

func TestDatabaseOutagesDoNotRepeatSteps(t *testing.T) {
	s := newCrashStack(t)
	admin := connect(t, os.Getenv("DBSHIFT_TEST_POSTGRES_URL"))
	name := s.metadataURL[strings.LastIndex(s.metadataURL, "/")+1:]
	name, _, _ = strings.Cut(name, "?")
	ctx, cancel := context.WithCancel(t.Context())
	cut := 0
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	go func() {
		defer close(done)
		// The outages end after a while: on a busy computer, connecting can take
		// longer than the time between two of them.
		for end := time.Now().Add(10 * time.Second); ctx.Err() == nil && time.Now().Before(end); {
			// Only the child's connections: this test uses the database too.
			tag, err := admin.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND application_name = 'child'", name)
			if err == nil {
				cut += int(tag.RowsAffected())
			}
			time.Sleep(20*time.Millisecond + rand.N(100*time.Millisecond))
		}
	}()
	s.metadataURL += "&application_name=child"
	s.child("never", "kill")
	s.waitFor("completion", completed)
	cancel()
	<-done
	s.assertOnce()
	if cut < 5 {
		t.Errorf("only %d connections were cut, so this proves little", cut)
	}
	t.Logf("cut %d connections", cut)
}

func TestLeasePassesToOneWorker(t *testing.T) {
	s := newCrashStack(t)
	ctx := t.Context()
	claim := func(owner string) *metadata.Claim {
		c, err := s.store.ClaimRun(ctx, owner, 200*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := claim("a")
	if first == nil || claim("b") != nil {
		t.Fatal("a leased run was claimed twice, or not at all")
	}
	if _, _, _, err := s.store.BeginStep(ctx, first.Lease); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	second := claim("b")
	if second == nil || second.Token <= first.Token {
		t.Fatalf("after expiry: %+v", second)
	}
	if _, err := s.store.RenewLease(ctx, first.Lease, time.Minute); !errors.Is(err, metadata.ErrLeaseLost) {
		t.Errorf("old lease renewed: %v", err)
	}
	for name, write := range map[string]func(metadata.Lease) error{
		"begin":  func(l metadata.Lease) error { _, _, _, err := s.store.BeginStep(ctx, l); return err },
		"finish": func(l metadata.Lease) error { return s.store.FinishStep(ctx, l, "", nil) },
		"retry":  func(l metadata.Lease) error { return s.store.RetryStep(ctx, l, "", 0) },
		"giveup": func(l metadata.Lease) error { return s.store.GiveUp(ctx, l, "") },
		"free":   func(l metadata.Lease) error { return s.store.ReleaseRun(ctx, l) },
	} {
		if err := write(first.Lease); !errors.Is(err, metadata.ErrLeaseLost) {
			t.Errorf("%s with the old lease: %v", name, err)
		}
	}
	// Giving a lease back ends it, even before anyone else claims the run.
	if err := s.store.ReleaseRun(ctx, second.Lease); err != nil {
		t.Fatal(err)
	}
	if err := s.store.FinishStep(ctx, second.Lease, "", nil); !errors.Is(err, metadata.ErrLeaseLost) {
		t.Errorf("finish with a released lease: %v", err)
	}
}

func TestApprovalRules(t *testing.T) {
	s := newCrashStack(t)
	s.work("")
	// Wait without approving.
	var run *metadata.Run
	for run = s.run(); run.NeedsApproval == ""; run = s.run() {
		time.Sleep(10 * time.Millisecond)
	}
	still := func(why string) {
		t.Helper()
		time.Sleep(150 * time.Millisecond)
		if now := s.run(); now.State != workflow.Preflight || s.effects()[workflow.Bootstrap] != 0 {
			t.Fatalf("%s: run went on to %s", why, now.State)
		}
	}
	still("not approved")
	for _, wrong := range []struct {
		gate workflow.Gate
		hash string
	}{{workflow.CutoverGate, run.PlanHash}, {workflow.BootstrapGate, "other"}, {workflow.BootstrapGate, ""}} {
		if err := s.store.ApproveRun(t.Context(), s.command(), wrong.gate, wrong.hash); !errors.Is(err, metadata.ErrPlanChanged) {
			t.Errorf("approve %+v: %v", wrong, err)
		}
	}
	approve := `INSERT INTO dbshift.approvals (run_id, gate, plan_hash, user_id, reason, expires_at) VALUES ($1, 'bootstrap', $2, $3, 'x', now() + $4::interval)`
	s.exec(s.pool, approve, run.ID, run.PlanHash, s.approver.ID, -time.Second)
	still("expired approval")
	s.exec(s.pool, approve, run.ID, "other", s.approver.ID, time.Hour)
	still("approval of another plan")
	s.exec(s.pool, "UPDATE dbshift.role_assignments SET role = 'operator'")
	s.exec(s.pool, approve, run.ID, run.PlanHash, s.approver.ID, time.Hour)
	still("approver lost the role")
	s.exec(s.pool, "UPDATE dbshift.role_assignments SET role = 'approver'")
	s.waitFor("next gate", func(r *metadata.Run) bool { return r.NeedsApproval == workflow.CutoverGate })
}

// flakyStep fails in the ways a step can.
type flakyStep struct {
	effectStep
	calls *atomic.Int32
	run   func(ctx context.Context, call int32) error
}

func (f flakyStep) Run(ctx context.Context, op worker.Op) (worker.Outcome, error) {
	if op.State == workflow.Preflight {
		if err := f.run(ctx, f.calls.Add(1)); err != nil {
			return worker.Outcome{}, err
		}
	}
	return f.effectStep.Run(ctx, op)
}

func TestRetries(t *testing.T) {
	for name, test := range map[string]struct {
		run     func(ctx context.Context, call int32) error
		calls   int32
		state   workflow.State
		message string
	}{
		"recovers": {func(_ context.Context, call int32) error {
			if call < 3 {
				return &worker.Failure{Message: "busy"}
			}
			return nil
		}, 3, workflow.Preflight, ""},
		"keeps failing": {func(context.Context, int32) error { return errors.New("password=hunter2") }, 5,
			workflow.Failed, "Unexpected error. The control plane log has the details."},
		"cannot succeed": {func(context.Context, int32) error { return &worker.Failure{Message: "blocked", Permanent: true} }, 1,
			workflow.Failed, "blocked"},
		"panics": {func(context.Context, int32) error { panic("oops") }, 5,
			workflow.Failed, "Unexpected error. The control plane log has the details."},
	} {
		t.Run(name, func(t *testing.T) {
			s := newCrashStack(t)
			step := flakyStep{effectStep{s.world, ""}, &atomic.Int32{}, test.run}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); newTestEngine(s.store, step, nil).Run(ctx) }()
			defer func() { cancel(); <-done }()
			for deadline := time.Now().Add(10 * time.Second); s.run().FinishedAt == nil && s.run().NeedsApproval == ""; {
				if time.Now().After(deadline) {
					t.Fatal("never settled")
				}
				time.Sleep(10 * time.Millisecond)
			}
			run := s.run()
			if run.State != test.state || run.LastError != test.message || step.calls.Load() != test.calls {
				t.Errorf("%s, %q, %d calls", run.State, run.LastError, step.calls.Load())
			}
		})
	}
}

// blockingStep runs until it is interrupted.
type blockingStep struct {
	effectStep
	started chan struct{}
}

func (b blockingStep) Run(ctx context.Context, _ worker.Op) (worker.Outcome, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	return worker.Outcome{}, ctx.Err()
}

func TestInterruptions(t *testing.T) {
	s := newCrashStack(t)
	step := blockingStep{effectStep{s.world, ""}, make(chan struct{}, 10)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); newTestEngine(s.store, step, nil).Run(ctx) }()
	<-step.started
	time.Sleep(3 * testLease)
	if len(step.started) != 0 {
		t.Error("a long step lost its lease")
	}
	// Shutting down hands the run over at once and does not use up an attempt.
	cancel()
	<-done
	if run := s.run(); run.Steps[0].Attempts != 0 {
		t.Errorf("%d attempts counted after a clean shutdown", run.Steps[0].Attempts)
	}
	ctx, cancel = context.WithCancel(t.Context())
	done = make(chan struct{})
	go func() { defer close(done); newTestEngine(s.store, step, nil).Run(ctx) }()
	defer func() { cancel(); <-done }()
	<-step.started
	if err := s.store.AbortRun(t.Context(), s.command(), false); err != nil {
		t.Fatal(err)
	}
	s.waitFor("abort", func(r *metadata.Run) bool { return r.State == workflow.Aborted })
	if err := s.store.StartRun(t.Context(), s.command(), workflow.DryRun); err != nil {
		t.Errorf("cannot start again after an abort: %v", err)
	}
}
