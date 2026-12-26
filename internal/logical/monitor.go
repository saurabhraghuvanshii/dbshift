package logical

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// Measurement is what both servers said at one moment.
type Measurement struct {
	MeasuredAt time.Time  `json:"measured_at"`
	Databases  []Measured `json:"databases"`
}

// Measured is one database. A part that could not be read is nil and has a
// problem instead, never a guess.
type Measured struct {
	Name          string                 `json:"name"`
	Source        *postgres.Publisher    `json:"source"`
	SourceProblem string                 `json:"source_problem"`
	Target        *postgres.Subscription `json:"target"`
	TargetProblem string                 `json:"target_problem"`
	// Problem says why replication cannot go on by itself.
	Problem string `json:"problem"`
}

// atOnce bounds how many databases are measured at the same time.
const atOnce = 4

// Measure asks both servers about every database of a run.
func Measure(ctx context.Context, s scan.Scanner, plan metadata.Plan, runID string) (Measurement, error) {
	e, err := load(ctx, s, plan, runID)
	if err != nil {
		return Measurement{}, err
	}
	// Before that, a missing slot or subscription is no problem.
	started, err := s.Store.StepBegun(ctx, runID, workflow.Syncing)
	if err != nil {
		return Measurement{}, err
	}
	m := Measurement{MeasuredAt: time.Now(), Databases: make([]Measured, len(plan.Databases))}
	var wg sync.WaitGroup
	free := make(chan struct{}, atOnce)
	for i, d := range e.databases() {
		wg.Go(func() {
			free <- struct{}{}
			defer func() { <-free }()
			m.Databases[i] = e.measure(ctx, d, started)
		})
	}
	wg.Wait()
	return m, nil
}

func (e ends) measure(ctx context.Context, d database, started bool) Measured {
	m := Measured{Name: d.Name}
	source, _, err := postgres.ReadPublisher(ctx, e.s.Policy, d.source, d.name, "0/0")
	if err != nil {
		m.SourceProblem = say(err)
	} else {
		m.Source = &source
	}
	target, err := postgres.ReadSubscription(ctx, e.s.Policy, d.target, d.name)
	switch {
	case err == nil:
		m.Target = target
	case started || postgres.SQLState(err) != "3D000": // the database does not exist yet
		m.TargetProblem = say(err)
	}
	if started && m.TargetProblem == "" {
		m.Problem = broken(m.Source, m.Target)
	}
	return m
}

func say(err error) string {
	var problem *postgres.Problem
	if errors.As(err, &problem) {
		return problem.Message
	}
	return "Could not be read."
}
