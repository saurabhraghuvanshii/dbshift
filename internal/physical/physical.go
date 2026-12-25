// Package physical moves a whole PostgreSQL server by streaming replication:
// a verified base backup, then a standby that follows the source.
package physical

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
	"github.com/saurabhraghuvanshii/dbshift/internal/worker"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// Steps returns the steps of a live physical migration that this version can
// do. Cutover comes later, so there is nothing after READY.
func Steps(scanner scan.Scanner) map[workflow.State]worker.Step {
	return map[workflow.State]worker.Step{
		workflow.Preflight: worker.Preflight{Scanner: scanner, Mode: workflow.Live},
		workflow.Bootstrap: bootstrap{scanner},
		workflow.Syncing:   syncing{scanner},
		workflow.Ready:     ready{scanner},
	}
}

// SlotName names a run's replication slot. The name proves whose it is.
func SlotName(runID string) string { return "dbshift_" + strings.ReplaceAll(runID, "-", "") }

// pair is both ends of a run.
type pair struct {
	source, target metadata.Connection
	sourceParams   postgres.Params
	// standbyParams reach the target once it is a copy. Its roles and
	// passwords are then the source's.
	standbyParams postgres.Params
	slot          string
}

func load(ctx context.Context, s scan.Scanner, migrationID, runID string) (pair, error) {
	p := pair{slot: SlotName(runID)}
	plan, err := s.Store.Migration(ctx, migrationID)
	if err != nil {
		return p, err
	}
	if p.source, err = s.Store.Connection(ctx, plan.SourceID); err != nil {
		return p, err
	}
	if p.target, err = s.Store.Connection(ctx, plan.TargetID); err != nil {
		return p, err
	}
	if p.sourceParams, err = s.Store.ConnectionParams(ctx, plan.SourceID); err != nil {
		return p, err
	}
	target, err := s.Store.ConnectionParams(ctx, plan.TargetID)
	p.standbyParams = p.sourceParams
	p.standbyParams.Host, p.standbyParams.Port = target.Host, target.Port
	p.standbyParams.TLSMode, p.standbyParams.CACert = target.TLSMode, target.CACert
	return p, err
}

// failure turns a known problem into one that may be shown.
func failure(where string, err error) error {
	var problem *postgres.Problem
	var refused *agent.Error
	switch {
	case errors.As(err, &problem):
		return &worker.Failure{Message: where + ": " + problem.Message, Err: err}
	case errors.As(err, &refused):
		return &worker.Failure{Message: refused.Message, Permanent: refused.Refused, Err: err}
	}
	return err
}

func stop(message string) error { return &worker.Failure{Message: message, Permanent: true} }

const (
	pollEvery = time.Second
	// patience is how long the agent may be away, for example during a
	// restart of the target, before the attempt counts as failed.
	patience = 2 * time.Minute
)

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// bootstrap copies the source over the target and starts it as a standby.
type bootstrap struct{ s scan.Scanner }

// Reconcile asks the agent, which keeps its own record. Anything short of a
// running standby is continued by Run, which joins work in progress.
func (b bootstrap) Reconcile(ctx context.Context, op worker.Op) (worker.Finding, worker.Outcome, error) {
	p, err := load(ctx, b.s, op.MigrationID, op.RunID)
	if err != nil {
		return worker.Unknown, worker.Outcome{}, err
	}
	status, err := b.s.Agents.Status(ctx, p.target.AgentAddress)
	if err != nil {
		return worker.Unknown, worker.Outcome{}, failure("Target", err)
	}
	if status.RunID == op.RunID && status.Phase == agent.Standby {
		return worker.Done, copied(status), nil
	}
	return worker.NotDone, worker.Outcome{}, nil
}

func copied(status agent.Status) worker.Outcome {
	if status.CopiedBytes == 0 { // the agent has restarted since
		return worker.Outcome{Detail: "The copy was verified and runs as a standby"}
	}
	return worker.Outcome{Detail: fmt.Sprintf("Copied %.1f MiB, verified it, and started it as a standby", float64(status.CopiedBytes)/(1<<20))}
}

func (b bootstrap) Run(ctx context.Context, op worker.Op) (worker.Outcome, error) {
	p, err := load(ctx, b.s, op.MigrationID, op.RunID)
	if err != nil {
		return worker.Outcome{}, err
	}
	subject, err := b.s.Store.Subject(ctx, op.RunID)
	if err != nil {
		return worker.Outcome{}, err
	}
	status, err := b.s.Agents.Status(ctx, p.target.AgentAddress)
	if err != nil {
		return worker.Outcome{}, failure("Target", err)
	}
	if status.RunID != op.RunID || status.Phase == agent.Idle || status.Phase == agent.Failed {
		// The approval may be old. Nothing has been replaced yet, so this is
		// the last chance to see that the target is no longer empty.
		if err := b.checkAgain(ctx, op, subject); err != nil {
			return worker.Outcome{}, err
		}
	}
	state, err := postgres.ReadSource(ctx, b.s.Policy, p.sourceParams, p.slot)
	if err != nil {
		return worker.Outcome{}, failure("Source", err)
	}
	if state.SystemIdentifier != subject.Source.SystemIdentifier || state.InRecovery {
		return worker.Outcome{}, stop("The source is no longer the primary server that was approved.")
	}
	if state.Slot != nil && state.Slot.WALStatus == "lost" {
		return worker.Outcome{}, stop(lostSlot)
	}
	if err := postgres.EnsureSlot(ctx, b.s.Policy, p.sourceParams, p.slot); err != nil {
		return worker.Outcome{}, failure("Source", err)
	}
	major, err := strconv.Atoi(strings.SplitN(subject.Source.Version, ".", 2)[0])
	if err != nil {
		return worker.Outcome{}, stop("The source's version could not be read.")
	}
	request := agent.CopyRequest{
		RunID: op.RunID, Token: op.Token, Slot: p.slot, SourceMajor: major,
		SourceSystem: subject.Source.SystemIdentifier, TargetSystem: subject.Target.SystemIdentifier,
		Password: p.sourceParams.Password.Reveal(),
		Source: agent.Source{
			Host: p.source.Host, Port: p.source.Port, Username: p.source.Username,
			TLSMode: p.source.TLSMode, CACert: p.source.CACert,
		},
	}
	if address := p.source.ReplicationAddress; address != "" {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return worker.Outcome{}, err
		}
		request.Source.Host = host
		if request.Source.Port, err = strconv.Atoi(port); err != nil {
			return worker.Outcome{}, err
		}
	}
	if status, err = b.s.Agents.Copy(ctx, p.target.AgentAddress, request); err != nil {
		return worker.Outcome{}, failure("Target", err)
	}
	return b.follow(ctx, op, p, status)
}

const lostSlot = "The source has deleted WAL that the target still needs, because max_slot_wal_keep_size was exceeded. Abort, then start again."

// checkAgain repeats the preflight right before the target is replaced.
func (b bootstrap) checkAgain(ctx context.Context, op worker.Op, subject workflow.Subject) error {
	plan, err := b.s.Store.Migration(ctx, op.MigrationID)
	if err != nil {
		return err
	}
	found, err := b.s.Check(ctx, plan)
	if err != nil {
		var server *scan.ServerError
		if errors.As(err, &server) {
			return &worker.Failure{Message: server.Message(), Err: err}
		}
		return err
	}
	if found.Report.SourceSystem != subject.Source.SystemIdentifier || found.Report.TargetSystem != subject.Target.SystemIdentifier {
		return stop("A server is no longer the one that was approved.")
	}
	for _, check := range found.Report.Checks {
		// The agent judges by itself whether it can copy. After a failed copy
		// it still belongs to this run, which the check would take for busy.
		if check.Status == preflight.Blocker && check.ID != "agent" {
			return stop("Something changed since the checks passed: " + check.Title + ".")
		}
	}
	return nil
}

// follow waits for the agent to finish.
func (b bootstrap) follow(ctx context.Context, op worker.Op, p pair, status agent.Status) (worker.Outcome, error) {
	seen := time.Now()
	for {
		switch {
		case status.RunID != op.RunID || status.Phase == agent.Idle || status.Phase == agent.Discarding:
			return worker.Outcome{}, stop("The agent no longer works on this run.")
		case status.Phase == agent.Failed:
			return worker.Outcome{}, &worker.Failure{Message: status.Error}
		case status.Phase == agent.Standby:
			return copied(status), nil
		}
		if err := pause(ctx, pollEvery); err != nil {
			return worker.Outcome{}, err
		}
		next, err := b.s.Agents.Status(ctx, p.target.AgentAddress)
		switch {
		case err == nil:
			status, seen = next, time.Now()
		case time.Since(seen) > patience:
			return worker.Outcome{}, failure("Target", err)
		}
	}
}

// caughtUp is how far behind a standby may be and still count as ready. A busy
// source is never at zero.
const caughtUp = 16 << 20

// syncing waits until the standby has replayed everything the source had
// written when the step began, and is close behind.
type syncing struct{ s scan.Scanner }

// Reconcile allows a repeat because the step only watches.
func (syncing) Reconcile(context.Context, worker.Op) (worker.Finding, worker.Outcome, error) {
	return worker.NotDone, worker.Outcome{}, nil
}

func (y syncing) Run(ctx context.Context, op worker.Op) (worker.Outcome, error) {
	mark := ""
	for {
		p, err := load(ctx, y.s, op.MigrationID, op.RunID)
		if err != nil {
			return worker.Outcome{}, err
		}
		source, _, reached, err := look(ctx, y.s, p, mark)
		var problem *postgres.Problem
		switch {
		case err != nil && !errors.As(err, &problem):
			return worker.Outcome{}, err
		// Either server may be restarting. That takes as long as it takes, and
		// the page shows it.
		case err == nil && mark == "":
			mark = source.Position
		case err == nil && reached && source.Sender != nil && source.Sender.State == "streaming" &&
			source.Sender.ReplayBehind != nil && *source.Sender.ReplayBehind <= caughtUp:
			return worker.Outcome{Detail: "The target replayed everything up to " + mark + " and follows the source"}, nil
		}
		if err := pause(ctx, pollEvery); err != nil {
			return worker.Outcome{}, err
		}
	}
}

// look reads both ends and makes sure they still belong together.
func look(ctx context.Context, s scan.Scanner, p pair, mark string) (source postgres.SourceState, target postgres.TargetState, reached bool, err error) {
	if source, err = postgres.ReadSource(ctx, s.Policy, p.sourceParams, p.slot); err != nil {
		return source, target, false, err
	}
	if mark == "" {
		mark = "FFFFFFFF/FFFFFFFF"
	}
	if target, reached, err = postgres.ReadTarget(ctx, s.Policy, p.standbyParams, mark); err != nil {
		return source, target, false, err
	}
	return source, target, reached, unrelated(source, target)
}

// unrelated reports a pair whose positions must not be compared. Those of
// different servers or timelines mean nothing to each other.
func unrelated(source postgres.SourceState, target postgres.TargetState) error {
	switch {
	case source.InRecovery:
		return stop("The source has become a standby.")
	case !target.InRecovery:
		return stop("The target no longer follows the source: it accepts writes of its own.")
	case source.SystemIdentifier != target.SystemIdentifier:
		return stop("The target is not a copy of this source.")
	case source.Timeline != target.Timeline:
		return stop("The source and the target are on different timelines. One of them was promoted.")
	case source.Slot == nil:
		return stop("The replication slot on the source is gone.")
	case source.Slot.WALStatus == "lost":
		return stop(lostSlot)
	}
	return nil
}

// ready confirms the state that people are about to rely on.
type ready struct{ s scan.Scanner }

func (ready) Reconcile(context.Context, worker.Op) (worker.Finding, worker.Outcome, error) {
	return worker.NotDone, worker.Outcome{}, nil
}

func (r ready) Run(ctx context.Context, op worker.Op) (worker.Outcome, error) {
	p, err := load(ctx, r.s, op.MigrationID, op.RunID)
	if err != nil {
		return worker.Outcome{}, err
	}
	source, _, _, err := look(ctx, r.s, p, "")
	if err != nil {
		return worker.Outcome{}, failure("Replication", err)
	}
	if source.Sender == nil || source.Sender.State != "streaming" {
		return worker.Outcome{}, &worker.Failure{Message: "The target is not connected to the source."}
	}
	return worker.Outcome{Detail: fmt.Sprintf("Streaming on timeline %d", source.Timeline)}, nil
}

// Cleanup puts the target's original server back and then drops the run's
// slot. An abort, which a person asked for with a reason, is the only thing
// that makes DBShift delete a slot, and only the one that carries the run's id.
func Cleanup(s scan.Scanner) func(context.Context, worker.Op) error {
	return func(ctx context.Context, op worker.Op) error {
		begun, err := s.Store.StepBegun(ctx, op.RunID, workflow.Bootstrap)
		if err != nil || !begun {
			return err
		}
		p, err := load(ctx, s, op.MigrationID, op.RunID)
		if err != nil {
			return err
		}
		// Even if the target cannot be reached, try to free the source, where
		// a forgotten slot would fill the disk. That works if the standby is
		// down too.
		targetErr := discard(ctx, s, op, p)
		if err := postgres.DropSlot(ctx, s.Policy, p.sourceParams, p.slot); err != nil {
			return errors.Join(failure("Cannot remove the replication slot "+p.slot+" from the source", err), targetErr)
		}
		return targetErr
	}
}

func discard(ctx context.Context, s scan.Scanner, op worker.Op, p pair) error {
	for {
		status, err := s.Agents.Discard(ctx, p.target.AgentAddress, agent.DiscardRequest{RunID: op.RunID, Token: op.Token})
		if err != nil {
			return failure("Target", err)
		}
		if status.Phase == agent.Idle || status.RunID != op.RunID {
			return nil
		}
		if err := pause(ctx, pollEvery); err != nil {
			return err
		}
	}
}
