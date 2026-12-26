// Package live lists every kind of run that this version can carry out.
package live

import (
	"context"

	"github.com/saurabhraghuvanshii/dbshift/internal/logical"
	"github.com/saurabhraghuvanshii/dbshift/internal/physical"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
	"github.com/saurabhraghuvanshii/dbshift/internal/worker"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// Steps returns the steps of every kind of run.
func Steps(s scan.Scanner) worker.Steps {
	return worker.Steps{
		{Mode: workflow.DryRun, Strategy: preflight.Physical}: worker.DryRunSteps(s),
		{Mode: workflow.DryRun, Strategy: preflight.Logical}:  worker.DryRunSteps(s),
		{Mode: workflow.Live, Strategy: preflight.Physical}:   physical.Steps(s),
		{Mode: workflow.Live, Strategy: preflight.Logical}:    logical.Steps(s),
	}
}

// Cleanup returns what undoes an aborted run. Dry runs leave nothing.
func Cleanup(s scan.Scanner) map[worker.Kind]func(context.Context, worker.Op) error {
	return map[worker.Kind]func(context.Context, worker.Op) error{
		{Mode: workflow.Live, Strategy: preflight.Physical}: physical.Cleanup(s),
		{Mode: workflow.Live, Strategy: preflight.Logical}:  logical.Cleanup(s),
	}
}
