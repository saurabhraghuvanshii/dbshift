// Package worker carries out migration runs. Any number of workers can share
// one metadata database, and any of them can die at any moment.
//
// Every step follows the same protocol: record that it begins, do it, record
// that it is done. After a crash the record says "begun", which leaves open
// whether the step took effect. The next worker therefore asks the step to
// find out, and never simply repeats it.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// Op describes one attempt at a step.
type Op struct {
	RunID       string
	MigrationID string
	State       workflow.State
	// Key is the same for every attempt. Use it to mark effects, so that
	// Reconcile can recognize them.
	Key string
	// Token grows with every claim. A system that can compare tokens must
	// refuse one that is lower than the highest it has seen: it comes from a
	// worker that was replaced without noticing.
	Token int64
}

// Outcome is what a finished step leaves behind.
type Outcome struct {
	// Detail is shown to people. It must not hold secrets.
	Detail  string
	Subject *workflow.Subject
}

// Finding is what is known about an earlier attempt.
type Finding int

// The findings. Unknown stops the run until a person has looked.
const (
	Unknown Finding = iota
	NotDone
	Done
)

// Step does the work of one state.
type Step interface {
	Run(ctx context.Context, op Op) (Outcome, error)
	// Reconcile finds out whether an earlier attempt took effect. It must not
	// change anything. NotDone allows Run to be called again.
	Reconcile(ctx context.Context, op Op) (Finding, Outcome, error)
}

// Failure is an error whose message may be shown to people.
type Failure struct {
	Message string
	// Permanent means that trying again cannot help.
	Permanent bool
	Err       error
}

func (f *Failure) Error() string {
	if f.Err != nil {
		return f.Message + ": " + f.Err.Error()
	}
	return f.Message
}
func (f *Failure) Unwrap() error { return f.Err }

// Permanent is a Failure that trying again cannot help.
func Permanent(message string) error { return &Failure{Message: message, Permanent: true} }

// Pause waits, or returns early with an error if ctx ends.
func Pause(ctx context.Context, d time.Duration) error {
	sleep(ctx, d)
	return ctx.Err()
}

// Kind is a kind of run.
type Kind struct {
	Mode     workflow.Mode
	Strategy preflight.Strategy
}

// Steps holds the implemented steps of each kind.
type Steps map[Kind]map[workflow.State]Step

// Config configures an Engine.
type Config struct {
	Log   *slog.Logger
	Store *metadata.Store
	Steps Steps
	// Cleanup removes what an aborted run made. It may be called again after
	// it succeeded.
	Cleanup map[Kind]func(context.Context, Op) error

	// The rest has defaults and is set only by tests.
	Lease   time.Duration
	Poll    time.Duration
	Watch   time.Duration // how often a live run at READY is checked
	Backoff func(failures int) time.Duration
	// Hook runs at each point where a crash could matter.
	Hook func(point string, state workflow.State)
}

const (
	concurrency = 4
	maxFailures = 5
	// Far more crashes than a restart or an outage causes, but few enough to
	// stop a step that keeps killing the process.
	maxAttempts = 25

	eventAge = 30 * 24 * time.Hour
	keyAge   = 7 * 24 * time.Hour
)

// Engine claims and advances runs.
type Engine struct {
	Config
	owner string
	// failing makes the workers log an outage once, not on every attempt.
	failing atomic.Bool
}

// New returns an Engine.
func New(cfg Config) *Engine {
	if cfg.Lease == 0 {
		cfg.Lease = 15 * time.Second
	}
	if cfg.Poll == 0 {
		cfg.Poll = time.Second
	}
	if cfg.Watch == 0 {
		cfg.Watch = 10 * time.Second
	}
	if cfg.Backoff == nil {
		cfg.Backoff = backoff
	}
	if cfg.Hook == nil {
		cfg.Hook = func(string, workflow.State) {}
	}
	host, _ := os.Hostname()
	return &Engine{Config: cfg, owner: fmt.Sprintf("%s/%d/%s", host, os.Getpid(), auth.NewSecret()[:8])}
}

// backoff waits about 2, 4, 8 and 16 seconds.
func backoff(failures int) time.Duration {
	base := time.Second << min(failures, 6)
	return base*3/4 + rand.N(base/2)
}

// Run works until ctx ends and every step in progress has stopped.
func (e *Engine) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range concurrency {
		wg.Go(func() { e.loop(ctx) })
	}
	wg.Go(func() { e.prune(ctx) })
	wg.Wait()
}

func (e *Engine) loop(ctx context.Context) {
	for ctx.Err() == nil {
		worked, err := e.work(ctx)
		if err != nil && ctx.Err() == nil && !e.failing.Swap(true) {
			e.Log.Error("worker cannot continue, will keep trying", "error", err)
		}
		if err == nil {
			e.failing.Store(false)
		}
		if !worked || err != nil {
			sleep(ctx, e.Poll)
		}
	}
}

func (e *Engine) prune(ctx context.Context) {
	for ctx.Err() == nil {
		if err := e.Store.Prune(ctx, eventAge, keyAge); err != nil && ctx.Err() == nil {
			e.Log.Error("cannot delete old events", "error", err)
		}
		sleep(ctx, time.Hour)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Why a step was interrupted.
var (
	errLeaseLost = errors.New("lease lost")
	errAbort     = errors.New("abort requested")
)

// work claims one run and does one thing for it. Errors mean the metadata
// database could not be used; the lease then runs out and the run is claimed
// again, starting from whatever was recorded.
func (e *Engine) work(ctx context.Context) (bool, error) {
	claim, err := e.Store.ClaimRun(ctx, e.owner, e.Lease)
	if err != nil || claim == nil {
		return false, err
	}
	e.Hook("claimed", claim.State)
	// Records are written even while shutting down, so that finished work is
	// not left looking unfinished.
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	switch {
	case claim.AbortRequested:
		err = e.abort(ctx, claim)
	case claim.NeedsApproval != workflow.NoGate && !claim.Approved:
		err = e.watch(ctx, claim)
	case claim.NeedsApproval != workflow.NoGate:
		e.Hook("approved", claim.State)
		err = e.Store.UseApproval(record, claim.Lease)
	default:
		err = e.step(ctx, claim)
	}
	if errors.Is(err, metadata.ErrLeaseLost) {
		e.Log.Warn("another worker took over", "run", claim.RunID, "state", claim.State)
		return true, nil
	}
	if err == nil {
		e.Hook("recorded", claim.State)
	}
	return true, err
}

func opFor(claim *metadata.Claim) Op {
	return Op{
		RunID: claim.RunID, MigrationID: claim.MigrationID, State: claim.State,
		Key: claim.RunID + ":" + string(claim.State), Token: claim.Token,
	}
}

func (e *Engine) abort(ctx context.Context, claim *metadata.Claim) error {
	message := "Aborted"
	if cleanup := e.Cleanup[Kind{claim.Mode, claim.Strategy}]; cleanup != nil {
		workCtx, stop := context.WithCancelCause(ctx)
		var renewing sync.WaitGroup
		renewing.Go(func() { e.renew(workCtx, stop, claim.Lease, true) })
		err := cleanup(workCtx, opFor(claim))
		why := context.Cause(workCtx)
		stop(nil)
		renewing.Wait()
		if err != nil {
			record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			problem := explain(err)
			switch {
			case errors.Is(why, errLeaseLost):
				return metadata.ErrLeaseLost
			case ctx.Err() != nil:
				return e.Store.RetryAbort(record, claim.Lease, "DBShift was stopped.", 0)
			case !claim.AbortForced:
				e.Log.Warn("cannot clean up", "run", claim.RunID, "error", err)
				return e.Store.RetryAbort(record, claim.Lease, problem, e.Backoff(3))
			}
			message = "Aborted without cleaning up: " + problem
		}
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return e.Store.FinishAbort(record, claim.Lease, message)
}

// explain returns the part of an error that people may see.
func explain(err error) string {
	var failure *Failure
	if errors.As(err, &failure) {
		return failure.Message
	}
	return "Unexpected error. The control plane log has the details."
}

func (e *Engine) step(ctx context.Context, claim *metadata.Claim) error {
	log := e.Log.With("run", claim.RunID, "state", claim.State, "token", claim.Token)
	step := e.Steps[Kind{claim.Mode, claim.Strategy}][claim.State]
	if step == nil {
		return e.Store.GiveUp(ctx, claim.Lease, "This version of DBShift cannot do this step.")
	}
	attempts, failures, first, err := e.Store.BeginStep(ctx, claim.Lease)
	if err != nil {
		return err
	}
	e.Hook("begun", claim.State)
	log.Info("step begins", "attempt", attempts)

	stepCtx, stop := context.WithCancelCause(ctx)
	var renewing sync.WaitGroup
	renewing.Go(func() { e.renew(stepCtx, stop, claim.Lease, false) })
	op := opFor(claim)
	finding, outcome, err := e.attempt(stepCtx, step, op, first, attempts)
	why := context.Cause(stepCtx)
	stop(nil)
	renewing.Wait()
	e.Hook("returned", claim.State)

	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var failure *Failure
	switch {
	case err == nil && finding == Done:
		return e.Store.FinishStep(record, claim.Lease, outcome.Detail, outcome.Subject)
	case err == nil: // Unknown
		return e.Store.GiveUp(record, claim.Lease, "DBShift cannot tell whether an interrupted step took effect. Check both servers before you resume.")
	case errors.Is(why, errLeaseLost):
		return metadata.ErrLeaseLost
	case errors.Is(why, errAbort):
		return e.Store.ReleaseRun(record, claim.Lease) // the next claim aborts it
	case ctx.Err() != nil:
		return e.Store.ReleaseRun(record, claim.Lease)
	}

	log.Warn("step failed", "attempt", attempts, "error", err)
	message := explain(err)
	permanent := errors.As(err, &failure) && failure.Permanent
	if failures++; failures >= maxFailures || permanent {
		return e.Store.GiveUp(record, claim.Lease, message)
	}
	return e.Store.RetryStep(record, claim.Lease, message, e.Backoff(failures))
}

// watch repeats the last step of a run that waits for approval. If that shows
// that the approver could no longer rely on it, a person must look.
func (e *Engine) watch(ctx context.Context, claim *metadata.Claim) error {
	step := e.Steps[Kind{claim.Mode, claim.Strategy}][claim.State]
	if step == nil {
		return e.Store.Rest(ctx, claim.Lease, e.Watch)
	}
	stepCtx, stop := context.WithCancelCause(ctx)
	var renewing sync.WaitGroup
	renewing.Go(func() { e.renew(stepCtx, stop, claim.Lease, false) })
	// Not the first attempt of many: a watch that fails is simply repeated.
	_, _, err := e.attempt(stepCtx, step, opFor(claim), true, 1)
	why := context.Cause(stepCtx)
	stop(nil)
	renewing.Wait()

	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var failure *Failure
	switch {
	case errors.Is(why, errLeaseLost):
		return metadata.ErrLeaseLost
	case why == nil && errors.As(err, &failure) && failure.Permanent:
		e.Log.Warn("a waiting run needs intervention", "run", claim.RunID, "state", claim.State, "error", err)
		return e.Store.GiveUp(record, claim.Lease, failure.Message)
	case why == nil && err != nil:
		e.Log.Warn("cannot check a waiting run", "run", claim.RunID, "state", claim.State, "error", err)
	}
	return e.Store.Rest(record, claim.Lease, e.Watch)
}

// attempt brings a step to a result. It returns Done or Unknown, or an error.
func (e *Engine) attempt(ctx context.Context, step Step, op Op, first bool, attempts int) (finding Finding, outcome Outcome, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	if attempts > maxAttempts {
		return Unknown, Outcome{}, &Failure{Message: "The step was interrupted too many times.", Permanent: true}
	}
	if !first {
		finding, outcome, err = step.Reconcile(ctx, op)
		if err != nil || finding != NotDone {
			return finding, outcome, err
		}
	}
	outcome, err = step.Run(ctx, op)
	return Done, outcome, err
}

// renew keeps the lease while a step runs, and interrupts the step when the
// lease may be lost or an abort is requested.
func (e *Engine) renew(ctx context.Context, stop context.CancelCauseFunc, lease metadata.Lease, aborting bool) {
	renewed := time.Now()
	for {
		sleep(ctx, e.Lease/3)
		if ctx.Err() != nil {
			return
		}
		asked := time.Now()
		callCtx, cancel := context.WithTimeout(ctx, e.Lease/3)
		abort, err := e.Store.RenewLease(callCtx, lease, e.Lease)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, metadata.ErrLeaseLost), err != nil && time.Since(renewed) > e.Lease*2/3:
			stop(errLeaseLost)
			return
		case err == nil && abort && !aborting:
			stop(errAbort)
			return
		case err == nil:
			renewed = asked
		}
	}
}
