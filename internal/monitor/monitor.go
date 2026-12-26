// Package monitor keeps measurements for a moment. However many people watch a
// run, its servers are asked at most once every two seconds.
package monitor

import (
	"context"
	"sync"
	"time"
)

const (
	timeout = 4 * time.Second // the console waits five
	maxAge  = 2 * time.Second
)

// Monitor holds the latest measurement of each run.
type Monitor struct {
	mu   sync.Mutex
	runs map[string]*measured
}

type measured struct {
	mu   sync.Mutex
	at   time.Time
	last any
}

// New returns an empty Monitor.
func New() *Monitor { return &Monitor{runs: map[string]*measured{}} }

// Measure returns a recent measurement of a run, or a new one from measure.
func (m *Monitor) Measure(ctx context.Context, runID string, measure func(context.Context) (any, error)) (any, error) {
	m.mu.Lock()
	for id, entry := range m.runs {
		if entry.mu.TryLock() {
			if id != runID && time.Since(entry.at) > time.Minute {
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
	if time.Since(entry.at) < maxAge {
		return entry.last, nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	at := time.Now()
	found, err := measure(ctx)
	if err == nil {
		entry.at, entry.last = at, found
	}
	return found, err
}
