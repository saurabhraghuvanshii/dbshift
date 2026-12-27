package physical

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
	"github.com/saurabhraghuvanshii/dbshift/internal/worker"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// Measurement is what both servers and the agent said at one moment. A part
// that could not be read is nil and has a problem instead, never a guess.
type Measurement struct {
	MeasuredAt    time.Time             `json:"measured_at"`
	Agent         *agent.Status         `json:"agent"`
	AgentProblem  string                `json:"agent_problem"`
	Source        *postgres.SourceState `json:"source"`
	SourceProblem string                `json:"source_problem"`
	// Target is nil while the original server is still in place.
	Target        *postgres.TargetState `json:"target"`
	TargetProblem string                `json:"target_problem"`
	// Problem says why the two do not belong together.
	Problem string `json:"problem"`
}

// Measure asks both servers and the agent.
func Measure(ctx context.Context, s scan.Scanner, migrationID, runID string) (Measurement, error) {
	p, err := load(ctx, s, migrationID, runID)
	if err != nil {
		return Measurement{}, err
	}
	m := Measurement{MeasuredAt: time.Now()}
	var wg sync.WaitGroup
	wg.Go(func() {
		status, err := s.Agents.Status(ctx, p.target.AgentAddress)
		if err != nil {
			m.AgentProblem = say(err)
			return
		}
		m.Agent = &status
	})
	wg.Go(func() {
		state, err := postgres.ReadSource(ctx, s.Policy, p.sourceParams, p.slot)
		if err != nil {
			m.SourceProblem = say(err)
			return
		}
		m.Source = &state
	})
	wg.Wait()
	// Until the copy is in place, the source's password must not be sent to
	// the target. If the agent cannot say, the run's own record decides.
	inPlace, err := inPlace(ctx, s, runID, m.Agent)
	if err != nil || !inPlace {
		return m, err
	}
	target, _, err := postgres.ReadTarget(ctx, s.Policy, p.standbyParams, "0/0")
	if err != nil {
		m.TargetProblem = say(err)
		return m, nil
	}
	m.Target = &target
	if m.Source != nil {
		var problem *worker.Failure
		if errors.As(unrelated(*m.Source, target), &problem) {
			m.Problem = problem.Message
		}
	}
	return m, nil
}

func inPlace(ctx context.Context, s scan.Scanner, runID string, status *agent.Status) (bool, error) {
	if status == nil {
		return s.Store.StepBegun(ctx, runID, workflow.Syncing)
	}
	return status.RunID == runID && status.Phase == agent.Standby, nil
}

// TargetParams returns how to reach the target of a run that may be replacing
// it: with its own login before the copy is in place, and with the source's
// after. there is false while it may be neither. status is nil if the agent
// did not answer.
func TargetParams(ctx context.Context, s scan.Scanner, migrationID, runID string, status *agent.Status) (params postgres.Params, there bool, err error) {
	p, err := load(ctx, s, migrationID, runID)
	if err != nil {
		return params, false, err
	}
	copied, err := inPlace(ctx, s, runID, status)
	if err != nil {
		return params, false, err
	}
	if copied {
		return p.standbyParams, true, nil
	}
	if status == nil {
		begun, err := s.Store.StepBegun(ctx, runID, workflow.Bootstrap)
		if err != nil || begun {
			return params, false, err
		}
	} else if status.Phase == agent.Swapping || status.Phase == agent.Discarding || status.Phase == agent.Standby {
		return params, false, nil
	}
	return p.targetParams, true, nil
}

func say(err error) string {
	var problem *postgres.Problem
	var known *agent.Error
	switch {
	case errors.As(err, &problem):
		return problem.Message
	case errors.As(err, &known):
		return known.Message
	}
	return "Could not be read."
}
