package metadata

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// ErrLeaseLost means another worker has taken over the run, or may do so.
var ErrLeaseLost = errors.New("the lease on this run was lost")

// runRow is what decisions about a run are based on, read under its row lock.
type runRow struct {
	ID             string
	MigrationID    string
	Mode           workflow.Mode
	State          workflow.State
	ResumeState    workflow.State
	NeedsApproval  workflow.Gate
	PlanHash       string
	AbortRequested bool
}

const selectRunRow = `
	SELECT id::text, migration_id::text, mode, state, resume_state, needs_approval, plan_hash, abort_requested
	FROM dbshift.runs `

// position is how far the run has got, also while it needs intervention.
func (r runRow) position() workflow.State {
	if r.State == workflow.NeedsIntervention {
		return r.ResumeState
	}
	return r.State
}

func (r runRow) event(ctx context.Context, tx pgx.Tx, kind, message string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO dbshift.events (migration_id, run_id, kind, state, message) VALUES ($1, $2, $3, $4, $5)`,
		r.MigrationID, r.ID, kind, r.State, message)
	return err
}

// Worker is the actor recorded for changes DBShift makes by itself.
var Worker = auth.Principal{Kind: auth.KindSystem, Label: "worker"}

// moveTo changes the run's state, frees it for the next claim and records both.
func (r runRow) moveTo(ctx context.Context, tx pgx.Tx, next workflow.State, message string) error {
	from := r.State
	resume := workflow.State("")
	if next == workflow.NeedsIntervention {
		resume = from
	}
	lastError := ""
	if next.Terminal() && next != workflow.Completed || next == workflow.NeedsIntervention {
		lastError = message
	}
	_, err := tx.Exec(ctx, `
		UPDATE dbshift.runs SET state = $2, resume_state = $3, last_error = $4, needs_approval = '', next_attempt_at = now(),
			finished_at = CASE WHEN $5 THEN now() END, lease_owner = '', lease_expires_at = '-infinity'
		WHERE id = $1`, r.ID, next, resume, lastError, next.Terminal())
	if err != nil {
		return err
	}
	r.State = next
	if err := r.event(ctx, tx, "state", message); err != nil {
		return err
	}
	return writeAudit(ctx, tx, Entry{
		Actor: Worker, Action: "run.state", Target: "migration:" + r.MigrationID, Outcome: Success,
		Detail: map[string]any{"run_id": r.ID, "from": from, "to": next, "message": message},
	})
}

const releaseLease = "UPDATE dbshift.runs SET lease_owner = '', lease_expires_at = '-infinity' WHERE id = $1"

// Lease is a worker's temporary right to work on a run.
type Lease struct {
	RunID string
	Owner string
	Token int64
}

// Claim is a leased run.
type Claim struct {
	Lease
	MigrationID    string
	Mode           workflow.Mode
	Strategy       preflight.Strategy
	State          workflow.State
	NeedsApproval  workflow.Gate
	AbortRequested bool
	AbortForced    bool
	// Approved means that NeedsApproval has been given.
	Approved bool
}

// An approval counts only while it is fresh, unused, for this exact plan, and
// while its giver may still approve. $1 is the list of roles that may.
const validApproval = `
	FROM dbshift.approvals a JOIN dbshift.role_assignments ra ON ra.user_id = a.user_id AND ra.role = ANY($1)
	WHERE a.run_id = r.id AND a.gate = r.needs_approval AND a.plan_hash = r.plan_hash
	  AND a.used_at IS NULL AND a.expires_at > now()`

// ClaimRun leases a run that has something to do. It returns nil if there is
// none. A live run that waits at READY must be looked at again and again,
// because people rely on its replication until the cutover.
func (s *Store) ClaimRun(ctx context.Context, owner string, lease time.Duration) (*Claim, error) {
	c := &Claim{Lease: Lease{Owner: owner}}
	err := s.pool.QueryRow(ctx, `
		UPDATE dbshift.runs r SET lease_token = lease_token + 1, lease_owner = $2, lease_expires_at = now() + $3::interval
		WHERE r.id = (
			SELECT r.id FROM dbshift.runs r
			WHERE r.finished_at IS NULL AND r.lease_expires_at <= now() AND r.next_attempt_at <= now() AND (r.abort_requested OR (
				r.state <> 'NEEDS_INTERVENTION'
				AND (r.needs_approval = '' OR r.mode = 'live' AND r.state = 'READY' OR EXISTS (SELECT `+validApproval+`))))
			ORDER BY r.next_attempt_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING r.id::text, r.lease_token, r.migration_id::text, r.mode, (SELECT strategy FROM dbshift.migrations WHERE id = r.migration_id),
			r.state, r.needs_approval, r.abort_requested, r.abort_forced, EXISTS (SELECT `+validApproval+`)`,
		auth.RolesWith(auth.ApproveMigrations), owner, lease).Scan(
		&c.RunID, &c.Token, &c.MigrationID, &c.Mode, &c.Strategy, &c.State, &c.NeedsApproval, &c.AbortRequested, &c.AbortForced, &c.Approved)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// RenewLease extends a lease and reports whether an abort was requested.
func (s *Store) RenewLease(ctx context.Context, l Lease, lease time.Duration) (abort bool, err error) {
	err = s.pool.QueryRow(ctx, `
		UPDATE dbshift.runs SET lease_expires_at = now() + $4::interval
		WHERE id = $1 AND lease_owner = $2 AND lease_token = $3 RETURNING abort_requested`,
		l.RunID, l.Owner, l.Token, lease).Scan(&abort)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrLeaseLost
	}
	return abort, err
}

// leased runs fn on the locked run, unless the lease has passed to another
// worker. A lease that has merely run out is still good while nobody took it.
func (s *Store) leased(ctx context.Context, l Lease, fn func(pgx.Tx, runRow) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectRunRow+"WHERE id = $1 AND lease_owner = $2 AND lease_token = $3 FOR UPDATE", l.RunID, l.Owner, l.Token)
		if err != nil {
			return err
		}
		r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[runRow])
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		if err != nil {
			return err
		}
		return fn(tx, r)
	})
}

// BeginStep records that the current step is about to run, before it does.
// first is false if it was begun before and may already have taken effect.
func (s *Store) BeginStep(ctx context.Context, l Lease) (attempts, failures int, first bool, err error) {
	err = s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		err := tx.QueryRow(ctx, "UPDATE dbshift.steps SET attempts = attempts + 1 WHERE run_id = $1 AND state = $2 RETURNING attempts, failures",
			r.ID, r.State).Scan(&attempts, &failures)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		attempts, first = 1, true
		_, err = tx.Exec(ctx, "INSERT INTO dbshift.steps (run_id, state) VALUES ($1, $2)", r.ID, r.State)
		return err
	})
	return attempts, failures, first, err
}

// FinishStep records that the current step is done and moves the run on: to
// the next state, to waiting for approval, or to aborted if that was asked.
// subject is set by the step that established what is being migrated.
func (s *Store) FinishStep(ctx context.Context, l Lease, detail string, subject *workflow.Subject) error {
	return s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		_, err := tx.Exec(ctx, "UPDATE dbshift.steps SET done_at = now(), detail = $3 WHERE run_id = $1 AND state = $2", r.ID, r.State, detail)
		if err != nil {
			return err
		}
		if subject != nil {
			if _, err := tx.Exec(ctx, "UPDATE dbshift.runs SET subject = $2, plan_hash = $3 WHERE id = $1", r.ID, subject, subject.Hash()); err != nil {
				return err
			}
		}
		if err := r.event(ctx, tx, "step_done", detail); err != nil {
			return err
		}
		next := r.State.Next()
		if r.AbortRequested && r.State.CanAbort() {
			_, err := tx.Exec(ctx, releaseLease, r.ID) // the next claim aborts it
			return err
		}
		if gate := next.GateBefore(); gate != workflow.NoGate {
			_, err := tx.Exec(ctx, `
				UPDATE dbshift.runs SET needs_approval = $2, last_error = '', next_attempt_at = now(),
					lease_owner = '', lease_expires_at = '-infinity' WHERE id = $1`, r.ID, gate)
			if err != nil {
				return err
			}
			return r.event(ctx, tx, "approval_needed", "Waiting for approval: "+string(gate))
		}
		return r.moveTo(ctx, tx, next, "Moved to "+string(next))
	})
}

// UseApproval spends the approval a run was waiting for and lets it continue.
func (s *Store) UseApproval(ctx context.Context, l Lease) error {
	return s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		if r.AbortRequested {
			_, err := tx.Exec(ctx, releaseLease, r.ID)
			return err
		}
		var approval string
		err := tx.QueryRow(ctx, "SELECT a.id::text FROM dbshift.runs r CROSS JOIN LATERAL (SELECT a.id "+validApproval+
			" ORDER BY a.expires_at DESC LIMIT 1) a WHERE r.id = $2",
			auth.RolesWith(auth.ApproveMigrations), r.ID).Scan(&approval)
		if errors.Is(err, pgx.ErrNoRows) {
			// It expired or its giver lost the role since the claim.
			_, err := tx.Exec(ctx, releaseLease, r.ID)
			return err
		}
		if err != nil {
			return err
		}
		// Spare approvals are spent too, so none is left for a later resume.
		_, err = tx.Exec(ctx, "UPDATE dbshift.approvals SET used_at = now() WHERE run_id = $1 AND gate = $2 AND used_at IS NULL", r.ID, r.NeedsApproval)
		if err != nil {
			return err
		}
		var done bool
		err = tx.QueryRow(ctx, "SELECT done_at IS NOT NULL FROM dbshift.steps WHERE run_id = $1 AND state = $2", r.ID, r.State).Scan(&done)
		if err != nil {
			return err
		}
		if done {
			next := r.State.Next()
			return r.moveTo(ctx, tx, next, "Moved to "+string(next))
		}
		// A resumed step, which was approved again.
		_, err = tx.Exec(ctx, "UPDATE dbshift.runs SET needs_approval = '', lease_owner = '', lease_expires_at = '-infinity' WHERE id = $1", r.ID)
		return err
	})
}

// RetryStep records a failure and schedules another attempt.
func (s *Store) RetryStep(ctx context.Context, l Lease, message string, after time.Duration) error {
	return s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		_, err := tx.Exec(ctx, `
			UPDATE dbshift.runs SET last_error = $2, next_attempt_at = now() + $3::interval,
				lease_owner = '', lease_expires_at = '-infinity' WHERE id = $1`, r.ID, message, after)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE dbshift.steps SET failures = failures + 1 WHERE run_id = $1 AND state = $2", r.ID, r.State); err != nil {
			return err
		}
		return r.event(ctx, tx, "retry", message)
	})
}

// Rest releases a run that waits, and has it looked at again later.
func (s *Store) Rest(ctx context.Context, l Lease, after time.Duration) error {
	return s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		_, err := tx.Exec(ctx, `
			UPDATE dbshift.runs r SET next_attempt_at = CASE WHEN abort_requested OR EXISTS (SELECT `+validApproval+`)
					THEN now() ELSE now() + $3::interval END,
				lease_owner = '', lease_expires_at = '-infinity' WHERE id = $2`, auth.RolesWith(auth.ApproveMigrations), r.ID, after)
		return err
	})
}

// GiveUp stops a run whose step cannot be finished, or no longer holds.
func (s *Store) GiveUp(ctx context.Context, l Lease, message string) error {
	return s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		// Otherwise resuming would skip the step, and people would read that it holds.
		if _, err := tx.Exec(ctx, "UPDATE dbshift.steps SET done_at = NULL, detail = '' WHERE run_id = $1 AND state = $2", r.ID, r.State); err != nil {
			return err
		}
		return r.moveTo(ctx, tx, r.State.GiveUp(), message)
	})
}

// StepBegun reports whether a run ever reached the given step.
func (s *Store) StepBegun(ctx context.Context, runID string, state workflow.State) (begun bool, err error) {
	err = s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM dbshift.steps WHERE run_id = $1 AND state = $2)", runID, state).Scan(&begun)
	return begun, err
}

// Subject returns what was approved for a run.
func (s *Store) Subject(ctx context.Context, runID string) (subject workflow.Subject, err error) {
	err = s.pool.QueryRow(ctx, "SELECT subject FROM dbshift.runs WHERE id = $1 AND subject IS NOT NULL", runID).Scan(&subject)
	return subject, translate(err)
}

// SaveSchema stores what a database looked like when its schema was copied.
// token is the lease's, so a worker that was replaced cannot store its own.
func (s *Store) SaveSchema(ctx context.Context, runID string, token int64, database string, objects map[string]string) error {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO dbshift.run_schemas (run_id, database, objects)
		SELECT id, $3, $4 FROM dbshift.runs WHERE id = $1 AND lease_token = $2 FOR SHARE
		ON CONFLICT (run_id, database) DO UPDATE SET objects = excluded.objects`, runID, token, database, objects)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return err
}

// Schema returns what SaveSchema stored.
func (s *Store) Schema(ctx context.Context, runID, database string) (objects map[string]string, err error) {
	err = s.pool.QueryRow(ctx, "SELECT objects FROM dbshift.run_schemas WHERE run_id = $1 AND database = $2", runID, database).Scan(&objects)
	return objects, translate(err)
}

// RetryAbort schedules another attempt at cleaning up. An abort is not
// finished until that succeeds or is given up on by a person.
func (s *Store) RetryAbort(ctx context.Context, l Lease, message string, after time.Duration) error {
	return s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		var known bool
		err := tx.QueryRow(ctx, `
			UPDATE dbshift.runs r SET last_error = $2, next_attempt_at = now() + $3::interval,
				lease_owner = '', lease_expires_at = '-infinity'
			FROM dbshift.runs before WHERE r.id = $1 AND before.id = r.id RETURNING before.last_error = $2`, r.ID, message, after).Scan(&known)
		if err != nil || known {
			return err
		}
		return r.event(ctx, tx, "retry", "Cannot clean up yet: "+message)
	})
}

// FinishAbort ends a run whose abort was requested.
func (s *Store) FinishAbort(ctx context.Context, l Lease, message string) error {
	return s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		if !r.AbortRequested || !r.position().CanAbort() {
			return ErrWrongState
		}
		return r.moveTo(ctx, tx, workflow.Aborted, message)
	})
}

// ReleaseRun gives up a lease because the worker is shutting down. The
// interrupted attempt does not count.
func (s *Store) ReleaseRun(ctx context.Context, l Lease) error {
	return s.leased(ctx, l, func(tx pgx.Tx, r runRow) error {
		_, err := tx.Exec(ctx, "UPDATE dbshift.steps SET attempts = greatest(attempts - 1, 0) WHERE run_id = $1 AND state = $2 AND done_at IS NULL", r.ID, r.State)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, releaseLease, r.ID)
		return err
	})
}

// Run is a run as people see it.
type Run struct {
	ID             string            `json:"id"`
	Mode           workflow.Mode     `json:"mode"`
	State          workflow.State    `json:"state"`
	ResumeState    workflow.State    `json:"resume_state"`
	Subject        *workflow.Subject `json:"subject"`
	PlanHash       string            `json:"plan_hash"`
	NeedsApproval  workflow.Gate     `json:"needs_approval"`
	AbortRequested bool              `json:"abort_requested"`
	AbortForced    bool              `json:"abort_forced"`
	LastError      string            `json:"last_error"`
	NextAttemptAt  time.Time         `json:"next_attempt_at"`
	CreatedAt      time.Time         `json:"created_at"`
	FinishedAt     *time.Time        `json:"finished_at"`
	CanAbort       bool              `json:"can_abort" db:"-"`
	Steps          []Step            `json:"steps" db:"-"`
	// Events are the latest ones, oldest first.
	Events []Event `json:"events" db:"-"`
}

// Step is one piece of work in a run.
type Step struct {
	State     workflow.State `json:"state"`
	Attempts  int            `json:"attempts"`
	Detail    string         `json:"detail"`
	StartedAt time.Time      `json:"started_at"`
	DoneAt    *time.Time     `json:"done_at"`
}

// Event is something that happened to a run.
type Event struct {
	ID        int64          `json:"id"`
	RunID     string         `json:"run_id"`
	Kind      string         `json:"kind"`
	State     workflow.State `json:"state"`
	Message   string         `json:"message"`
	CreatedAt time.Time      `json:"created_at"`
}

const selectEvents = "SELECT id, run_id::text, kind, state, message, created_at FROM dbshift.events "

// LatestRun returns the plan's newest run, or nil if it was never started.
func (s *Store) LatestRun(ctx context.Context, migrationID string) (*Run, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, mode, state, resume_state, subject, plan_hash, needs_approval, abort_requested, abort_forced, last_error,
		       next_attempt_at, created_at, finished_at
		FROM dbshift.runs WHERE migration_id = $1 ORDER BY created_at DESC, id LIMIT 1`, migrationID)
	if err != nil {
		return nil, err
	}
	run, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[Run])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	run.CanAbort = !run.AbortRequested && runRow{State: run.State, ResumeState: run.ResumeState}.position().CanAbort()
	run.Steps, err = list[Step](ctx, s, "SELECT state, attempts, detail, started_at, done_at FROM dbshift.steps WHERE run_id = $1 ORDER BY started_at", run.ID)
	if err != nil {
		return nil, err
	}
	run.Events, err = list[Event](ctx, s, selectEvents+"WHERE run_id = $1 ORDER BY id DESC LIMIT 200", run.ID)
	slices.Reverse(run.Events)
	return run, err
}

// Events returns a plan's events after the given one, oldest first. missed is
// true if some of them have been deleted.
func (s *Store) Events(ctx context.Context, migrationID string, after int64, limit int) (events []Event, missed bool, err error) {
	// Read the events first: if they are pruned in between, missed says so.
	events, err = list[Event](ctx, s, selectEvents+"WHERE migration_id = $1 AND id > $2 ORDER BY id LIMIT $3", migrationID, after, limit)
	if err != nil {
		return nil, false, err
	}
	err = s.pool.QueryRow(ctx, "SELECT events_pruned_through > $2 FROM dbshift.migrations WHERE id = $1", migrationID, after).Scan(&missed)
	return events, missed, translate(err)
}

// Prune deletes events of ended runs and idempotency keys older than the
// given ages.
func (s *Store) Prune(ctx context.Context, events, keys time.Duration) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			WITH gone AS (
				DELETE FROM dbshift.events e USING dbshift.runs r
				WHERE r.id = e.run_id AND r.finished_at IS NOT NULL AND e.created_at < now() - $1::interval
				RETURNING e.migration_id, e.id)
			UPDATE dbshift.migrations m SET events_pruned_through = greatest(m.events_pruned_through, g.last)
			FROM (SELECT migration_id, max(id) AS last FROM gone GROUP BY migration_id) g WHERE m.id = g.migration_id`, events)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM dbshift.idempotency_keys WHERE created_at < now() - $1::interval", keys)
		return err
	})
}
