// Package routing makes the gateway follow the routes in the metadata
// database. The database says what should be, the gateway what is.
package routing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
)

const every = 2 * time.Second

// System is who closes a reader that could write.
var System = auth.Principal{Kind: auth.KindSystem, Label: "gateway"}

// Reconciler sends routes to the gateway. Any number can run at the same time,
// because the gateway ignores all but the newest epoch.
type Reconciler struct {
	log     *slog.Logger
	store   *metadata.Store
	gateway *gateway.Client
	failing atomic.Bool // logs an outage once, not on every attempt
}

// New returns a Reconciler.
func New(log *slog.Logger, store *metadata.Store, client *gateway.Client) *Reconciler {
	return &Reconciler{log: log, store: store, gateway: client}
}

// Run reconciles until ctx ends.
func (r *Reconciler) Run(ctx context.Context) {
	for ctx.Err() == nil {
		_, err := r.Sync(ctx)
		if err != nil && ctx.Err() == nil && !r.failing.Swap(true) {
			r.log.Error("cannot reconcile routes, will keep trying", "error", err)
		}
		if err == nil && r.failing.Swap(false) {
			r.log.Info("routes are reconciled again")
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// Status asks the gateway what it does.
func (r *Reconciler) Status(ctx context.Context) (gateway.Status, error) {
	return r.gateway.Status(ctx)
}

// Sync compares every route once and sends those that the gateway lacks. It
// returns what the gateway said last.
func (r *Reconciler) Sync(ctx context.Context) (gateway.Status, error) {
	// The gateway first: read the other way round, a route that is made in
	// between would look as if the gateway were ahead of the database.
	status, err := r.gateway.Status(ctx)
	if err != nil {
		return status, err
	}
	has := map[string]gateway.Route{}
	for _, e := range status.Endpoints {
		has[e.Route.ID] = e.Route
	}
	// Someone promoted it, so a reader could now write there.
	promoted, err := r.store.PromotedReaders(ctx)
	if err != nil {
		return status, err
	}
	for _, e := range promoted {
		r.log.Warn("closing a reader whose server is no longer a standby", "endpoint", e.ID)
		err := r.store.SetEndpointState(ctx, System, e.ID, e.Epoch, gateway.Closed, 0, "Its server is no longer a standby")
		if err != nil && !errors.Is(err, metadata.ErrStaleEpoch) {
			return status, err
		}
	}
	endpoints, err := r.store.Endpoints(ctx)
	if err != nil {
		return status, err
	}
	for _, e := range endpoints {
		want := e.Route()
		have, known := has[e.ID]
		problem := ""
		switch {
		case known && have == want && e.AckedAt != nil:
		case known && have.Epoch > want.Epoch:
			problem = fmt.Sprintf("The gateway follows epoch %d, which DBShift does not know. Was the metadata database restored from a backup? DBShift will not change this route.", have.Epoch)
		case known && have.Epoch == want.Epoch && have != want:
			problem = "The gateway follows a different route with the same epoch. Was the metadata database restored from a backup? DBShift will not change this route."
		default:
			if want.Pool.Secret != "" && want.State != gateway.Removed {
				password, err := r.store.PoolPassword(ctx, want.Pool.Secret)
				if errors.Is(err, metadata.ErrNotFound) {
					continue // it was changed just now
				}
				if err != nil {
					return status, err
				}
				want.Pool.Password = string(password)
			}
			applied, err := r.gateway.Apply(ctx, want)
			var refused *gateway.Error
			switch {
			case err == nil:
				status = applied
			case errors.As(err, &refused) && refused.Code == gateway.Stale:
				continue // another control plane was faster; look again next time
			case errors.As(err, &refused) && refused.Code == gateway.Pending:
				continue // ask again next time
			case errors.As(err, &refused):
				problem = refused.Message
			default:
				return status, err
			}
		}
		if problem != "" {
			if e.Problem != problem {
				r.log.Warn("the gateway does not follow a route", "endpoint", e.ID, "epoch", e.Epoch, "problem", problem)
			}
			err = r.store.SetRouteProblem(ctx, e.ID, e.Epoch, problem)
		} else if e.AckedAt == nil || e.Problem != "" || e.State == gateway.Removed {
			err = r.store.AckRoute(ctx, e.ID, e.Epoch)
		}
		if err != nil {
			return status, err
		}
	}
	return status, nil
}
