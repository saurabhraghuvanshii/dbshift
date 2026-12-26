package metadata

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// Errors from commands on runs.
var (
	ErrRunActive     = errors.New("the plan has an unfinished run")
	ErrTargetBusy    = errors.New("another run is replacing the same target")
	ErrNoRun         = errors.New("the plan has no unfinished run")
	ErrWrongState    = errors.New("the run is not in a state that allows this")
	ErrPlanChanged   = errors.New("the approval does not match the run")
	ErrKeyReused     = errors.New("idempotency key was used for another request")
	errAlreadyExists = errors.New("command already took effect")
)

// ApprovalLifetime is how soon after an approval the approved work must start.
const ApprovalLifetime = time.Hour

// Command is a person's or script's instruction about a plan's run.
type Command struct {
	Actor       auth.Principal
	MigrationID string
	// Key and RequestHash make a repeated command harmless.
	Key         string
	RequestHash []byte
	Reason      string
}

// command runs fn once per idempotency key. The key is stored in the same
// transaction as the change, so a failed command can be tried again.
func (s *Store) command(ctx context.Context, c Command, action string, detail map[string]any, fn func(pgx.Tx) error) error {
	entry := Entry{Actor: c.Actor, Action: action, Target: "migration:" + c.MigrationID, Reason: c.Reason, Detail: detail}
	err := s.change(ctx, &entry, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO dbshift.idempotency_keys (actor_type, actor_id, key, request_hash) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING`, c.Actor.Kind, c.Actor.ID, c.Key, c.RequestHash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var earlier []byte
			err := tx.QueryRow(ctx, `
				SELECT request_hash FROM dbshift.idempotency_keys WHERE actor_type = $1 AND actor_id = $2 AND key = $3`,
				c.Actor.Kind, c.Actor.ID, c.Key).Scan(&earlier)
			switch {
			case err != nil:
				return err
			case !bytes.Equal(earlier, c.RequestHash):
				return ErrKeyReused
			}
			return errAlreadyExists
		}
		return fn(tx)
	})
	if errors.Is(err, errAlreadyExists) {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// StartRun begins carrying out a plan. Its connections cannot be changed until
// the run ends.
func (s *Store) StartRun(ctx context.Context, c Command, mode workflow.Mode) error {
	return s.command(ctx, c, "run.start", map[string]any{"mode": mode}, func(tx pgx.Tx) error {
		var source, target string
		var active bool
		// Locking the plan means that of two starts, the second sees the first.
		err := tx.QueryRow(ctx, "SELECT source_id::text, target_id::text FROM dbshift.migrations WHERE id = $1 FOR NO KEY UPDATE",
			c.MigrationID).Scan(&source, &target)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM dbshift.runs WHERE migration_id = $1 AND finished_at IS NULL)", c.MigrationID).Scan(&active)
		if err != nil {
			return err
		}
		if active {
			return ErrRunActive
		}
		if err := checkPurposes(ctx, tx, source, target); err != nil {
			return err
		}
		r := runRow{MigrationID: c.MigrationID, State: workflow.Preflight}
		err = tx.QueryRow(ctx, "INSERT INTO dbshift.runs (migration_id, mode, state, target_id) VALUES ($1, $2, $3, $4) RETURNING id::text",
			c.MigrationID, mode, r.State, target).Scan(&r.ID)
		if errors.Is(translate(err), ErrNameTaken) {
			return ErrTargetBusy // the plan's own runs were checked above
		}
		if err != nil {
			return err
		}
		message := c.Actor.Label + " started the migration"
		if mode == workflow.DryRun {
			message = c.Actor.Label + " started a dry run"
		}
		return r.event(ctx, tx, "started", message)
	})
}

// activeRun locks the plan's unfinished run.
func activeRun(ctx context.Context, tx pgx.Tx, migrationID string) (runRow, error) {
	rows, err := tx.Query(ctx, selectRunRow+"WHERE migration_id = $1 AND finished_at IS NULL FOR UPDATE", migrationID)
	if err != nil {
		return runRow{}, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[runRow])
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNoRun
	}
	return r, err
}

// ApproveRun lets a run pass the gate it is waiting at. planHash is what the
// approver was shown.
func (s *Store) ApproveRun(ctx context.Context, c Command, gate workflow.Gate, planHash string) error {
	detail := map[string]any{"gate": gate, "plan_hash": planHash}
	return s.command(ctx, c, "run.approve", detail, func(tx pgx.Tx) error {
		r, err := activeRun(ctx, tx, c.MigrationID)
		if err != nil {
			return err
		}
		if r.NeedsApproval == workflow.NoGate || r.AbortRequested {
			return ErrWrongState
		}
		if r.NeedsApproval != gate || r.PlanHash != planHash {
			return ErrPlanChanged
		}
		detail["run_id"] = r.ID
		_, err = tx.Exec(ctx, `
			INSERT INTO dbshift.approvals (run_id, gate, plan_hash, user_id, reason, expires_at)
			VALUES ($1, $2, $3, $4, $5, now() + $6::interval)`, r.ID, gate, planHash, c.Actor.ID, c.Reason, ApprovalLifetime)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE dbshift.runs SET next_attempt_at = now() WHERE id = $1", r.ID); err != nil {
			return err
		}
		return r.event(ctx, tx, "approved", c.Actor.Label+" approved "+string(gate)+": "+c.Reason)
	})
}

// AbortRun asks the worker to abandon a run and remove what it made. It is
// refused once fencing may have begun. With force, a run that is already being
// aborted ends even if something cannot be removed.
func (s *Store) AbortRun(ctx context.Context, c Command, force bool) error {
	detail := map[string]any{"force": force}
	return s.command(ctx, c, "run.abort", detail, func(tx pgx.Tx) error {
		r, err := activeRun(ctx, tx, c.MigrationID)
		if err != nil {
			return err
		}
		if !r.position().CanAbort() || r.AbortRequested != force {
			return ErrWrongState
		}
		detail["run_id"] = r.ID
		if _, err := tx.Exec(ctx, "UPDATE dbshift.runs SET abort_requested = true, abort_forced = $2, last_error = '', next_attempt_at = now() WHERE id = $1", r.ID, force); err != nil {
			return err
		}
		message := " asked to abort: "
		if force {
			message = " asked to end the run without cleaning up: "
		}
		return r.event(ctx, tx, "abort_requested", c.Actor.Label+message+c.Reason)
	})
}

// ResumeRun continues a run after an intervention. Work that needed approval
// needs it again, because the earlier one was for the moment it was given.
func (s *Store) ResumeRun(ctx context.Context, c Command) error {
	detail := map[string]any{}
	return s.command(ctx, c, "run.resume", detail, func(tx pgx.Tx) error {
		r, err := activeRun(ctx, tx, c.MigrationID)
		if err != nil {
			return err
		}
		if r.State != workflow.NeedsIntervention || r.AbortRequested {
			return ErrWrongState
		}
		detail["run_id"] = r.ID
		r.State = r.ResumeState
		if _, err := tx.Exec(ctx, "UPDATE dbshift.steps SET attempts = 0, failures = 0 WHERE run_id = $1 AND state = $2", r.ID, r.State); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE dbshift.runs SET state = resume_state, resume_state = '', needs_approval = $2, next_attempt_at = now()
			WHERE id = $1`, r.ID, r.State.GateOver())
		if err != nil {
			return err
		}
		return r.event(ctx, tx, "resumed", c.Actor.Label+" resumed the run: "+c.Reason)
	})
}

// refuseActiveRun fails if a run that has not ended matches the condition.
func refuseActiveRun(ctx context.Context, tx pgx.Tx, where, id string) error {
	var active bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM dbshift.runs r JOIN dbshift.migrations m ON m.id = r.migration_id
		               WHERE r.finished_at IS NULL AND `+where+`)`, id).Scan(&active)
	if err == nil && active {
		return ErrRunActive
	}
	return err
}
