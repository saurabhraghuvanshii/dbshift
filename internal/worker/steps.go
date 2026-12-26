package worker

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// DryRunSteps returns the steps of a dry run: the real preflight, and nothing
// in place of the others.
func DryRunSteps(scanner scan.Scanner) map[workflow.State]Step {
	dry := map[workflow.State]Step{}
	for _, state := range workflow.Working() {
		dry[state] = skipped{}
	}
	dry[workflow.Preflight] = Preflight{scanner, workflow.DryRun}
	return dry
}

// skipped stands in for a step during a dry run.
type skipped struct{}

func (skipped) Run(context.Context, Op) (Outcome, error) {
	return Outcome{Detail: "Dry run: skipped, nothing was changed"}, nil
}

func (skipped) Reconcile(context.Context, Op) (Finding, Outcome, error) {
	return NotDone, Outcome{}, nil
}

const scanTimeout = 5 * time.Minute

// Preflight checks the plan against the servers as they are now, whatever
// earlier reports said. It fixes the identity of what will be approved.
type Preflight struct {
	Scanner scan.Scanner
	Mode    workflow.Mode
}

// Reconcile allows a repeat because the scan only reads.
func (Preflight) Reconcile(context.Context, Op) (Finding, Outcome, error) {
	return NotDone, Outcome{}, nil
}

// Problems that may go away by themselves.
var passing = []string{"unreachable", "timeout", "server_error"}

func (p Preflight) Run(ctx context.Context, op Op) (Outcome, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	plan, err := p.Scanner.Store.Migration(ctx, op.MigrationID)
	if err != nil {
		return Outcome{}, err
	}
	found, err := p.Scanner.Check(ctx, plan)
	if err != nil {
		var server *scan.ServerError
		if errors.As(err, &server) {
			return Outcome{}, &Failure{server.Message(), !slices.Contains(passing, server.Problem.Code), err}
		}
		return Outcome{}, err
	}
	if p.Mode == workflow.Live && plan.Strategy == preflight.Physical && found.Target.AgentAddress == "" {
		return Outcome{}, &Failure{Message: "The target connection has no agent address, so DBShift cannot replace its data.", Permanent: true}
	}
	report := found.Report
	err = p.Scanner.Store.SaveReport(ctx, metadata.Worker, plan.ID, report, found.Source.UpdatedAt, found.Target.UpdatedAt)
	if err != nil {
		return Outcome{}, err
	}
	if report.Verdict != preflight.Compatible {
		return Outcome{}, &Failure{Message: "The checks found blockers. Fix them, then start again.", Permanent: true}
	}
	server := func(c metadata.Connection, version, system string) workflow.Server {
		return workflow.Server{Name: c.Name, Host: c.Host, Port: c.Port, Version: version, SystemIdentifier: system}
	}
	return Outcome{
		Detail: "The checks found no blockers",
		Subject: &workflow.Subject{
			RunID: op.RunID, Mode: p.Mode, Strategy: plan.Strategy, Databases: report.Databases,
			Source: server(found.Source, report.SourceVersion, report.SourceSystem),
			Target: server(found.Target, report.TargetVersion, report.TargetSystem),
		},
	}, nil
}

// CheckAgain repeats the preflight right before a target is changed, because
// the approval may be old. It ignores the named checks.
func CheckAgain(ctx context.Context, s scan.Scanner, op Op, subject workflow.Subject, ignore ...string) error {
	plan, err := s.Store.Migration(ctx, op.MigrationID)
	if err != nil {
		return err
	}
	found, err := s.Check(ctx, plan)
	if err != nil {
		var server *scan.ServerError
		if errors.As(err, &server) {
			return &Failure{Message: server.Message(), Err: err}
		}
		return err
	}
	if found.Report.SourceSystem != subject.Source.SystemIdentifier || found.Report.TargetSystem != subject.Target.SystemIdentifier {
		return Permanent("A server is no longer the one that was approved.")
	}
	for _, check := range found.Report.Checks {
		if check.Status == preflight.Blocker && !slices.Contains(ignore, check.ID) {
			return Permanent("Something changed since the checks passed: " + check.Title + ".")
		}
	}
	return nil
}
