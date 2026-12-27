package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/physical"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
)

// Config configures a Collector.
type Config struct {
	Log     *slog.Logger
	Scanner scan.Scanner
	// Gateway is nil if this install has none.
	Gateway *gateway.Client

	// The rest has defaults and is set only by tests.
	Every time.Duration // between two measurements of one server
	Poll  time.Duration
}

const (
	concurrency = 4
	timeout     = 15 * time.Second
	// lease is how long a measurement may take, records included, before
	// another process may repeat it.
	lease = time.Minute
	// slowest is how rarely a server that fails is still tried, in intervals.
	slowest = 8
)

// Collector measures servers. Any number of processes can run one: the
// metadata database hands each measurement to one of them.
type Collector struct {
	Config
	failing atomic.Bool // logs an outage once, not on every attempt
}

// New returns a Collector.
func New(cfg Config) *Collector {
	if cfg.Every == 0 {
		cfg.Every = 15 * time.Second
	}
	if cfg.Poll == 0 {
		cfg.Poll = 2 * time.Second
	}
	return &Collector{Config: cfg}
}

// Run measures until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range concurrency {
		wg.Go(func() {
			for ctx.Err() == nil {
				worked, err := c.one(ctx)
				if err != nil && ctx.Err() == nil && !c.failing.Swap(true) {
					c.Log.Error("cannot record measurements, will keep trying", "error", err)
				}
				if err == nil {
					c.failing.Store(false)
				}
				if !worked || err != nil {
					select {
					case <-ctx.Done():
					case <-time.After(c.Poll):
					}
				}
			}
		})
	}
	wg.Wait()
}

// errReplaced means that the server's data is being swapped right now, so
// there is nothing to measure and nothing wrong.
var errReplaced = errors.New("the target is being replaced")

// one measures the server that has waited longest, if one is due.
func (c *Collector) one(ctx context.Context) (bool, error) {
	due, err := c.Scanner.Store.ClaimMeasurement(ctx, lease)
	if err != nil || due == nil {
		return false, err
	}
	measured, err := c.measure(ctx, *due)
	if ctx.Err() != nil {
		return true, nil // the lease runs out and the measurement is repeated
	}
	var changes []metadata.AlertChange
	switch {
	case errors.Is(err, errReplaced):
		return true, c.Scanner.Store.SkipMeasurement(ctx, *due, "DBShift is replacing this server's data.", c.Every)
	case err != nil:
		message := "The server could not be measured. The control plane log has the details."
		var problem *postgres.Problem
		if errors.As(err, &problem) {
			message = problem.Message
		}
		if due.Failures == 0 {
			c.Log.Warn("cannot measure server", "connection", due.ConnectionID, "error", err)
		}
		changes, err = c.Scanner.Store.FailMeasurement(ctx, *due, message, min(c.Every<<min(due.Failures, 10), slowest*c.Every))
	default:
		carry(measured, due.Before)
		changes, err = c.Scanner.Store.SaveMeasurement(ctx, *due, *measured, evaluate(measured, due.Limits), c.Every)
	}
	for _, change := range changes {
		c.Log.Warn("alert "+change.Change, "connection", due.ConnectionID, "kind", change.Kind, "subject", change.Subject,
			"severity", change.Severity, "message", change.Message)
	}
	return true, err
}

func (c *Collector) measure(ctx context.Context, due metadata.Due) (*metadata.Measured, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	m := &metadata.Measured{}
	var status *agent.Status
	if due.AgentAddress != "" {
		found, err := c.Scanner.Agents.Status(ctx, due.AgentAddress)
		if err == nil {
			status = &found
			m.DiskFreeBytes = &found.FreeBytes
			if found.DiskBytes > 0 { // older agents do not say
				m.DiskTotalBytes = &found.DiskBytes
			}
		} else {
			m.AgentProblem = "The agent did not answer."
			var known *agent.Error
			if errors.As(err, &known) {
				m.AgentProblem = known.Message
			}
		}
	}
	params, err := c.Scanner.Store.ConnectionParams(ctx, due.ConnectionID)
	if err != nil {
		return nil, err
	}
	if due.RunID != "" {
		var there bool
		if params, there, err = physical.TargetParams(ctx, c.Scanner, due.MigrationID, due.RunID, status); err != nil {
			return nil, err
		} else if !there {
			return nil, errReplaced
		}
	}
	if m.Server, err = postgres.ReadServer(ctx, c.Scanner.Policy, params); err != nil {
		return nil, err
	}
	var p *proxy
	if c.Gateway != nil {
		// Asked after the server, and it remembers ended sessions, so it knows
		// every one that the server showed.
		p = &proxy{Endpoints: map[string]bool{}}
		if p.Sessions, err = c.Gateway.Sessions(ctx); err != nil {
			p.Problem = "The gateway did not answer, so sessions from its address were left out."
		}
		endpoints, err := c.Scanner.Store.Endpoints(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range endpoints {
			if e.ConnectionID == due.ConnectionID {
				p.Endpoints[e.ID] = true
			}
		}
	}
	m.Consumers = sample(m.Server, p)
	return m, nil
}
