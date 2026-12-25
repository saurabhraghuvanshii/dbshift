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

const (
	measureTimeout = 4 * time.Second // the console waits five
	measureAge     = 2 * time.Second
)

// Monitor measures replication on request. However many people watch a run, it
// asks the servers at most once every two seconds.
type Monitor struct {
	mu   sync.Mutex
	runs map[string]*measured
}

type measured struct {
	mu   sync.Mutex
	last Measurement
}

// NewMonitor returns an empty Monitor.
func NewMonitor() *Monitor { return &Monitor{runs: map[string]*measured{}} }

// Measure returns a recent measurement of a run.
func (m *Monitor) Measure(ctx context.Context, s scan.Scanner, migrationID, runID string) (Measurement, error) {
	m.mu.Lock()
	for id, entry := range m.runs {
		if entry.mu.TryLock() {
			if id != runID && time.Since(entry.last.MeasuredAt) > time.Minute {
				delete(m.runs, id)
			}
			entry.mu.Unlock()
		}
	}
	entry := m.runs[runID]
	if entry == nil {
		entry = &measured{}
		m.runs[runID] = entry
	}
	m.mu.Unlock()

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if time.Since(entry.last.MeasuredAt) < measureAge {
		return entry.last, nil
	}
	found, err := measure(ctx, s, migrationID, runID)
	if err == nil {
		entry.last = found
	}
	return found, err
}

func measure(ctx context.Context, s scan.Scanner, migrationID, runID string) (Measurement, error) {
	ctx, cancel := context.WithTimeout(ctx, measureTimeout)
	defer cancel()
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
	inPlace := m.Agent != nil && m.Agent.RunID == runID && m.Agent.Phase == agent.Standby
	if m.Agent == nil {
		if inPlace, err = s.Store.StepBegun(ctx, runID, workflow.Syncing); err != nil {
			return m, err
		}
	}
	if !inPlace {
		return m, nil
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
