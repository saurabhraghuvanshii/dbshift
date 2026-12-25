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

// AvailableSteps returns the steps this version can do. There are none for
// live runs yet, so the API refuses to start one.
func AvailableSteps(scanner scan.Scanner) Steps {
	dry := map[workflow.State]Step{}
	for _, state := range workflow.Working() {
		dry[state] = skipped{}
	}
	dry[workflow.Preflight] = preflightStep{scanner, workflow.DryRun}
	return Steps{workflow.DryRun: dry}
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

// preflightStep checks the plan against the servers as they are now, whatever
// earlier reports said. It fixes the identity of what will be approved.
type preflightStep struct {
	scanner scan.Scanner
	mode    workflow.Mode
}

// Reconcile allows a repeat because the scan only reads.
func (preflightStep) Reconcile(context.Context, Op) (Finding, Outcome, error) {
	return NotDone, Outcome{}, nil
}

// Problems that may go away by themselves.
var passing = []string{"unreachable", "timeout", "server_error"}

func (p preflightStep) Run(ctx context.Context, op Op) (Outcome, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	plan, err := p.scanner.Store.Migration(ctx, op.MigrationID)
	if err != nil {
		return Outcome{}, err
	}
	found, err := p.scanner.Check(ctx, plan)
	if err != nil {
		var server *scan.ServerError
		if errors.As(err, &server) {
			return Outcome{}, &Failure{server.Message(), !slices.Contains(passing, server.Problem.Code), err}
		}
		return Outcome{}, err
	}
	report := found.Report
	err = p.scanner.Store.SaveReport(ctx, metadata.Worker, plan.ID, report, found.Source.UpdatedAt, found.Target.UpdatedAt)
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
			RunID: op.RunID, Mode: p.mode, Strategy: plan.Strategy, Databases: report.Databases,
			Source: server(found.Source, report.SourceVersion, report.SourceSystem),
			Target: server(found.Target, report.TargetVersion, report.TargetSystem),
		},
	}, nil
}
