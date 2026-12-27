package metadata

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

// Errors from changes of endpoints.
var (
	ErrStaleEpoch     = errors.New("the route has a newer epoch")
	ErrPortTaken      = errors.New("another endpoint uses the port")
	ErrDatabaseRouted = errors.New("the database already has an endpoint")
	ErrNotRoutable    = errors.New("the connection cannot be behind an endpoint")
	// ErrEndpointServer means that an edit would move an endpoint to another
	// server, which only a cutover may do.
	ErrEndpointServer = errors.New("an endpoint relies on this connection")
)

// Endpoint is one of the gateway's ports and its current route.
type Endpoint struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Port           int           `json:"port"`
	ConnectionID   string        `json:"connection_id"`
	ConnectionName string        `json:"connection_name"`
	Database       string        `json:"database"`
	Problem        string        `json:"problem"`
	Epoch          int64         `json:"epoch"`
	State          gateway.State `json:"state"`
	BackendHost    string        `json:"backend_host"`
	BackendPort    int           `json:"backend_port"`
	ChangedAt      time.Time     `json:"changed_at"`
	// AckedAt is nil until the gateway has confirmed the current epoch.
	AckedAt *time.Time `json:"acked_at"`
}

// Route returns what the gateway should follow.
func (e Endpoint) Route() gateway.Route {
	return gateway.Route{ID: e.ID, Name: e.Name, Listen: e.Port, State: e.State, Host: e.BackendHost, Port: e.BackendPort, Epoch: e.Epoch}
}

const selectEndpoints = `
	SELECT e.id::text, e.name, e.port, c.id::text, c.name, e.database, e.problem, e.epoch, r.state, r.host, r.port, r.created_at, r.acked_at
	FROM dbshift.endpoints e JOIN dbshift.connections c ON c.id = e.connection_id
	JOIN dbshift.route_epochs r ON r.endpoint_id = e.id AND r.epoch = e.epoch `

// Endpoints lists endpoints by name, also those the gateway still has to remove.
func (s *Store) Endpoints(ctx context.Context) ([]Endpoint, error) {
	return list[Endpoint](ctx, s, selectEndpoints+"ORDER BY e.name")
}

// Endpoint returns one endpoint.
func (s *Store) Endpoint(ctx context.Context, id string) (Endpoint, error) {
	rows, err := s.pool.Query(ctx, selectEndpoints+"WHERE e.id = $1", id)
	if err != nil {
		return Endpoint{}, err
	}
	e, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Endpoint])
	return e, translate(err)
}

// RouteEpoch is one route an endpoint had.
type RouteEpoch struct {
	Epoch     int64         `json:"epoch"`
	State     gateway.State `json:"state"`
	Host      string        `json:"host"`
	Port      int           `json:"port"`
	Actor     string        `json:"actor"`
	Reason    string        `json:"reason"`
	CreatedAt time.Time     `json:"created_at"`
	AckedAt   *time.Time    `json:"acked_at"`
}

// RouteEpochs returns an endpoint's latest routes, newest first.
func (s *Store) RouteEpochs(ctx context.Context, id string, limit int) ([]RouteEpoch, error) {
	return list[RouteEpoch](ctx, s, `
		SELECT epoch, state, host, port, actor_label, reason, created_at, acked_at
		FROM dbshift.route_epochs WHERE endpoint_id = $1 ORDER BY epoch DESC LIMIT $2`, id, limit)
}

// EndpointInput is a new endpoint.
type EndpointInput struct {
	Name         string
	Port         int
	ConnectionID string
	Database     string
	Reason       string
}

func routable(purpose string, found postgres.Discovery) bool {
	return purpose == "source" && !found.InRecovery
}

// CreateEndpoint adds an endpoint that leads to a source. Leading one to a
// target is what a cutover does, after fencing the source.
func (s *Store) CreateEndpoint(ctx context.Context, actor auth.Principal, in EndpointInput) (id string, err error) {
	entry := Entry{Actor: actor, Action: "endpoint.create", Reason: in.Reason, Detail: map[string]any{
		"name": in.Name, "port": in.Port, "connection_id": in.ConnectionID, "database": in.Database, "epoch": 1,
	}}
	err = s.change(ctx, &entry, func(tx pgx.Tx) error {
		var purpose, host string
		var port int
		var found postgres.Discovery
		// The lock keeps the address from changing before the route exists.
		err := tx.QueryRow(ctx, "SELECT purpose, host, port, discovery FROM dbshift.connections WHERE id = $1 FOR SHARE", in.ConnectionID).Scan(
			&purpose, &host, &port, &found)
		if err != nil {
			return err
		}
		known := found.DatabasesTruncated
		for _, database := range found.Databases {
			known = known || database.Name == in.Database
		}
		if !routable(purpose, found) || !known {
			return ErrNotRoutable
		}
		err = tx.QueryRow(ctx, "INSERT INTO dbshift.endpoints (name, port, connection_id, database, epoch) VALUES ($1, $2, $3, $4, 1) RETURNING id::text",
			in.Name, in.Port, in.ConnectionID, in.Database).Scan(&id)
		if err != nil {
			return err
		}
		entry.Target = "endpoint:" + id
		return insertRoute(ctx, tx, id, 1, gateway.Open, host, port, actor.Label, in.Reason)
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.ConstraintName {
		case "endpoints_port":
			return "", ErrPortTaken
		case "endpoints_database":
			return "", ErrDatabaseRouted
		}
	}
	return id, translate(err)
}

func insertRoute(ctx context.Context, tx pgx.Tx, id string, epoch int64, state gateway.State, host string, port int, actor, reason string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO dbshift.route_epochs (endpoint_id, epoch, state, host, port, actor_label, reason) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		id, epoch, state, host, port, actor, reason)
	return err
}

// SetEndpointState opens, closes or removes an endpoint, unless its route is
// no longer the one with the given epoch.
func (s *Store) SetEndpointState(ctx context.Context, actor auth.Principal, id string, epoch int64, state gateway.State, reason string) error {
	entry := Entry{Actor: actor, Action: "endpoint." + map[gateway.State]string{gateway.Open: "open", gateway.Closed: "close", gateway.Removed: "remove"}[state],
		Target: "endpoint:" + id, Reason: reason}
	return translate(s.change(ctx, &entry, func(tx pgx.Tx) error {
		var name, host string
		var current int64
		var port int
		var was gateway.State
		err := tx.QueryRow(ctx, `
			SELECT e.name, e.epoch, r.state, r.host, r.port FROM dbshift.endpoints e
			JOIN dbshift.route_epochs r ON r.endpoint_id = e.id AND r.epoch = e.epoch WHERE e.id = $1 FOR UPDATE OF e`, id).Scan(&name, &current, &was, &host, &port)
		if err != nil {
			return err
		}
		if current != epoch || was == state || was == gateway.Removed {
			return ErrStaleEpoch
		}
		entry.Detail = map[string]any{"name": name, "epoch": epoch + 1}
		if err := insertRoute(ctx, tx, id, epoch+1, state, host, port, actor.Label, reason); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE dbshift.endpoints SET epoch = $2, problem = '' WHERE id = $1", id, epoch+1)
		return err
	}))
}

// moveEndpoints gives endpoints of an edited connection a route to its new
// address. The caller holds the connection's lock.
func moveEndpoints(ctx context.Context, tx pgx.Tx, actor auth.Principal, connectionID string, in ConnectionInput, found *postgres.Discovery) error {
	var before postgres.Discovery
	var host string
	var port int
	err := tx.QueryRow(ctx, `
		SELECT discovery, host, port FROM dbshift.connections c
		WHERE id = $1 AND EXISTS (SELECT FROM dbshift.endpoints e WHERE e.connection_id = c.id)`, connectionID).Scan(&before, &host, &port)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !routable(in.Purpose, *found) || found.SystemIdentifier != before.SystemIdentifier {
		return ErrEndpointServer
	}
	if in.Host == host && in.Port == port {
		return nil
	}
	_, err = tx.Exec(ctx, `
		WITH moved AS (
			UPDATE dbshift.endpoints SET epoch = epoch + 1, problem = '' WHERE connection_id = $1 RETURNING id, epoch)
		INSERT INTO dbshift.route_epochs (endpoint_id, epoch, state, host, port, actor_label, reason)
		SELECT m.id, m.epoch, r.state, $2, $3, $4, 'The connection''s address changed'
		FROM moved m JOIN dbshift.route_epochs r ON r.endpoint_id = m.id AND r.epoch = m.epoch - 1`, connectionID, in.Host, in.Port, actor.Label)
	return err
}

// AckRoute records that the gateway follows a route. A removed endpoint is
// forgotten then; the audit log keeps what happened to it.
func (s *Store) AckRoute(ctx context.Context, id string, epoch int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			DELETE FROM dbshift.endpoints e USING dbshift.route_epochs r
			WHERE e.id = $1 AND e.epoch = $2 AND r.endpoint_id = e.id AND r.epoch = e.epoch AND r.state = 'removed'`, id, epoch); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE dbshift.endpoints SET problem = '' WHERE id = $1 AND epoch = $2 AND problem <> ''", id, epoch); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE dbshift.route_epochs SET acked_at = now() WHERE endpoint_id = $1 AND epoch = $2 AND acked_at IS NULL", id, epoch)
		return err
	})
}

// SetRouteProblem records why the gateway does not follow a route.
func (s *Store) SetRouteProblem(ctx context.Context, id string, epoch int64, problem string) error {
	_, err := s.pool.Exec(ctx, "UPDATE dbshift.endpoints SET problem = $3 WHERE id = $1 AND epoch = $2 AND problem <> $3", id, epoch, problem)
	return err
}
