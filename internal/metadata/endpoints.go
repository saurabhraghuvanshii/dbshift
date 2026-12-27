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
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

// Errors from changes of endpoints.
var (
	ErrStaleEpoch     = errors.New("the route has a newer epoch")
	ErrPortTaken      = errors.New("another endpoint uses the port")
	ErrDatabaseRouted = errors.New("the database already has an endpoint")
	ErrNotStandby     = errors.New("a reader needs a standby")
	ErrNoPool         = errors.New("a new pool needs a password")
	ErrNotRoutable    = errors.New("the connection cannot be behind an endpoint")
	// ErrEndpointServer means that an edit would move an endpoint to another
	// server, which only a cutover may do.
	ErrEndpointServer = errors.New("an endpoint relies on this connection")
)

// Roles of an endpoint.
const (
	Writer = "writer"
	Reader = "reader"
)

// RouteSettings is the part of a route besides its server. Its pool never
// has a password here.
type RouteSettings struct {
	Drain          int          `json:"drain_seconds"`
	MaxConnections int          `json:"max_connections"`
	Pool           gateway.Pool `json:"pool,omitzero"`
}

// Endpoint is one of the gateway's ports and its current route.
type Endpoint struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Role           string        `json:"role"`
	Port           int           `json:"port"`
	ConnectionID   string        `json:"connection_id"`
	ConnectionName string        `json:"connection_name"`
	Database       string        `json:"database"`
	Problem        string        `json:"problem"`
	Epoch          int64         `json:"epoch"`
	State          gateway.State `json:"state"`
	BackendHost    string        `json:"backend_host"`
	BackendPort    int           `json:"backend_port"`
	Settings       RouteSettings `json:"settings"`
	ChangedAt      time.Time     `json:"changed_at"`
	// AckedAt is nil until the gateway has confirmed the current epoch.
	AckedAt *time.Time `json:"acked_at"`
}

// Route returns what the gateway should follow, without the password of its
// pool.
func (e Endpoint) Route() gateway.Route {
	return gateway.Route{
		ID: e.ID, Name: e.Name, Listen: e.Port, State: e.State, Host: e.BackendHost, Port: e.BackendPort, Epoch: e.Epoch,
		Drain: e.Settings.Drain, MaxConnections: e.Settings.MaxConnections, Pool: e.Settings.Pool,
	}
}

const selectEndpoints = `
	SELECT e.id::text, e.name, e.role, e.port, c.id::text, c.name, e.database, e.problem, e.epoch, r.state, r.host, r.port, r.settings, r.created_at, r.acked_at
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

// PoolPassword opens one version of a pool's password.
func (s *Store) PoolPassword(ctx context.Context, id string) (secret.Value, error) {
	var keyID string
	var sealed []byte
	err := s.pool.QueryRow(ctx, `
		SELECT s.key_id, s.sealed FROM dbshift.secrets s JOIN dbshift.endpoints e ON e.pool_secret_id = s.id WHERE s.id = $1`, id).Scan(&keyID, &sealed)
	if err != nil {
		return "", translate(err)
	}
	return s.box.Open(id, keyID, sealed)
}

// RouteEpoch is one route an endpoint had.
type RouteEpoch struct {
	Epoch     int64         `json:"epoch"`
	State     gateway.State `json:"state"`
	Host      string        `json:"host"`
	Port      int           `json:"port"`
	Settings  RouteSettings `json:"settings"`
	Actor     string        `json:"actor"`
	Reason    string        `json:"reason"`
	CreatedAt time.Time     `json:"created_at"`
	AckedAt   *time.Time    `json:"acked_at"`
}

// RouteEpochs returns an endpoint's latest routes, newest first.
func (s *Store) RouteEpochs(ctx context.Context, id string, limit int) ([]RouteEpoch, error) {
	return list[RouteEpoch](ctx, s, `
		SELECT epoch, state, host, port, settings, actor_label, reason, created_at, acked_at
		FROM dbshift.route_epochs WHERE endpoint_id = $1 ORDER BY epoch DESC LIMIT $2`, id, limit)
}

// EndpointInput is a new endpoint.
type EndpointInput struct {
	Name         string
	Role         string
	Port         int
	ConnectionID string
	Database     string
	Reason       string
}

// routable says whether an endpoint may lead to a server. A writer never leads
// to a standby, nor a reader to a primary, where it could write.
func routable(role, purpose string, found postgres.Discovery) error {
	switch {
	case role == Reader && !found.InRecovery:
		return ErrNotStandby
	case purpose != "source" || role != Reader && found.InRecovery:
		return ErrNotRoutable
	}
	return nil
}

// CreateEndpoint adds an endpoint that leads to a source. Leading one to a
// target is what a cutover does, after fencing the source.
func (s *Store) CreateEndpoint(ctx context.Context, actor auth.Principal, in EndpointInput) (id string, err error) {
	entry := Entry{Actor: actor, Action: "endpoint.create", Reason: in.Reason, Detail: map[string]any{
		"name": in.Name, "role": in.Role, "port": in.Port, "connection_id": in.ConnectionID, "database": in.Database, "epoch": 1,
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
		if err := routable(in.Role, purpose, found); err != nil {
			return err
		}
		if !known {
			return ErrNotRoutable
		}
		if err := takePort(ctx, tx, in.Port, ""); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, "INSERT INTO dbshift.endpoints (name, role, port, connection_id, database, epoch) VALUES ($1, $2, $3, $4, $5, 1) RETURNING id::text",
			in.Name, in.Role, in.Port, in.ConnectionID, in.Database).Scan(&id)
		if err != nil {
			return err
		}
		entry.Target = "endpoint:" + id
		return insertRoute(ctx, tx, id, route{epoch: 1, state: gateway.Open, host: host, port: port}, actor.Label, in.Reason)
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "endpoints_database" {
		return "", ErrDatabaseRouted
	}
	return id, translate(err)
}

// takePort fails if another endpoint or pool has the port. Until the end of
// the transaction, nobody else can take one.
func takePort(ctx context.Context, tx pgx.Tx, port int, owner string) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('dbshift.gateway_ports'))"); err != nil {
		return err
	}
	var taken bool
	err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM dbshift.endpoints WHERE port = $1 OR pool_port = $1 AND id::text <> $2)", port, owner).Scan(&taken)
	if err == nil && taken {
		return ErrPortTaken
	}
	return err
}

// route is the content of an epoch.
type route struct {
	epoch    int64
	state    gateway.State
	host     string
	port     int
	settings RouteSettings
}

func insertRoute(ctx context.Context, tx pgx.Tx, id string, r route, actor, reason string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO dbshift.route_epochs (endpoint_id, epoch, state, host, port, settings, actor_label, reason) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		id, r.epoch, r.state, r.host, r.port, r.settings, actor, reason)
	return err
}

// changeRoute gives an endpoint its next epoch, unless its route is no longer
// the one with the given epoch.
func (s *Store) changeRoute(ctx context.Context, actor auth.Principal, action, id string, epoch int64, reason string, fn func(pgx.Tx, *route, map[string]any) error) error {
	entry := Entry{Actor: actor, Action: action, Target: "endpoint:" + id, Reason: reason}
	return translate(s.change(ctx, &entry, func(tx pgx.Tx) error {
		var name string
		var r route
		err := tx.QueryRow(ctx, `
			SELECT e.name, e.epoch, r.state, r.host, r.port, r.settings FROM dbshift.endpoints e
			JOIN dbshift.route_epochs r ON r.endpoint_id = e.id AND r.epoch = e.epoch WHERE e.id = $1 FOR UPDATE OF e`, id).Scan(
			&name, &r.epoch, &r.state, &r.host, &r.port, &r.settings)
		if err != nil {
			return err
		}
		if r.epoch != epoch || r.state == gateway.Removed {
			return ErrStaleEpoch
		}
		r.epoch++
		entry.Detail = map[string]any{"name": name, "epoch": r.epoch}
		if err := fn(tx, &r, entry.Detail); err != nil {
			return err
		}
		if err := insertRoute(ctx, tx, id, r, actor.Label, reason); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE dbshift.endpoints SET epoch = $2, problem = '' WHERE id = $1", id, r.epoch)
		return err
	}))
}

// SetEndpointState opens, closes or removes an endpoint. When it is closed,
// connections may go on for drain seconds.
func (s *Store) SetEndpointState(ctx context.Context, actor auth.Principal, id string, epoch int64, state gateway.State, drain int, reason string) error {
	action := "endpoint." + map[gateway.State]string{gateway.Open: "open", gateway.Closed: "close", gateway.Removed: "remove"}[state]
	return s.changeRoute(ctx, actor, action, id, epoch, reason, func(_ pgx.Tx, r *route, detail map[string]any) error {
		// Closing again with less time ends a drain early.
		if r.state == state && (state != gateway.Closed || r.settings.Drain == 0) {
			return ErrStaleEpoch
		}
		r.state, r.settings.Drain = state, drain
		if drain > 0 {
			detail["drain_seconds"] = drain
		}
		return nil
	})
}

// EndpointLimits are the settings people choose for an endpoint.
type EndpointLimits struct {
	MaxConnections int
	// Pool has no TLS settings and no version of its password. Its zero value
	// turns pooling off.
	Pool gateway.Pool
	// Password is empty to keep the one there is.
	Password secret.Value
	Reason   string
}

// SetEndpointLimits changes the limits and the pool of an endpoint.
func (s *Store) SetEndpointLimits(ctx context.Context, actor auth.Principal, id string, epoch int64, in EndpointLimits) error {
	return s.changeRoute(ctx, actor, "endpoint.settings", id, epoch, in.Reason, func(tx pgx.Tx, r *route, detail map[string]any) error {
		before := r.settings.Pool
		r.settings.MaxConnections = in.MaxConnections
		detail["max_connections"] = in.MaxConnections
		if in.Pool.Listen == 0 {
			r.settings.Pool = gateway.Pool{}
			_, err := tx.Exec(ctx, "UPDATE dbshift.endpoints SET pool_port = NULL, pool_secret_id = NULL WHERE id = $1", id)
			return errors.Join(err, dropSecret(ctx, tx, before.Secret))
		}
		p := in.Pool
		detail["pool"] = map[string]any{"port": p.Listen, "mode": p.Mode, "size": p.Size, "max_clients": p.MaxClients, "wait_seconds": p.Wait, "user": p.User}
		if err := takePort(ctx, tx, p.Listen, id); err != nil {
			return err
		}
		var mode string
		err := tx.QueryRow(ctx, "SELECT e.database, c.tls_mode, c.ca_cert FROM dbshift.endpoints e JOIN dbshift.connections c ON c.id = e.connection_id WHERE e.id = $1", id).Scan(
			&p.Database, &mode, &p.CA)
		if err != nil {
			return err
		}
		p.TLS, p.Secret = mode != "disable", before.Secret
		if in.Password == "" && (before.Secret == "" || before.User != p.User) {
			return ErrNoPool
		}
		if in.Password != "" {
			if p.Secret, err = s.insertSecret(ctx, tx, in.Password); err != nil {
				return err
			}
		}
		r.settings.Pool = p
		if _, err := tx.Exec(ctx, "UPDATE dbshift.endpoints SET pool_port = $2, pool_secret_id = $3 WHERE id = $1", id, p.Listen, p.Secret); err != nil {
			return err
		}
		if p.Secret != before.Secret {
			return dropSecret(ctx, tx, before.Secret)
		}
		return nil
	})
}

func dropSecret(ctx context.Context, tx pgx.Tx, id string) error {
	if id == "" {
		return nil
	}
	_, err := tx.Exec(ctx, "DELETE FROM dbshift.secrets WHERE id = $1", id)
	return err
}

// moveEndpoints gives endpoints of an edited connection a route to its new
// address. The caller holds the connection's lock.
func moveEndpoints(ctx context.Context, tx pgx.Tx, actor auth.Principal, connectionID string, in ConnectionInput, found *postgres.Discovery) error {
	var before postgres.Discovery
	err := tx.QueryRow(ctx, "SELECT discovery FROM dbshift.connections WHERE id = $1", connectionID).Scan(&before)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT e.id::text, e.role, r.epoch, r.state, r.host, r.port, r.settings FROM dbshift.endpoints e
		JOIN dbshift.route_epochs r ON r.endpoint_id = e.id AND r.epoch = e.epoch WHERE e.connection_id = $1 ORDER BY e.id FOR UPDATE OF e`, connectionID)
	if err != nil {
		return err
	}
	type endpoint struct {
		id, role string
		route
	}
	endpoints, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (e endpoint, err error) {
		err = row.Scan(&e.id, &e.role, &e.epoch, &e.state, &e.host, &e.port, &e.settings)
		return e, err
	})
	if err != nil {
		return err
	}
	for _, e := range endpoints {
		if routable(e.role, in.Purpose, *found) != nil || found.SystemIdentifier != before.SystemIdentifier {
			return ErrEndpointServer
		}
		next := e.route
		next.epoch++
		next.host, next.port = in.Host, in.Port
		if next.settings.Pool.Listen != 0 {
			next.settings.Pool.TLS, next.settings.Pool.CA = in.TLSMode != "disable", in.CACert
		}
		moved := next.host != e.host || next.port != e.port
		// A promoted copy has the same system identifier, but not the timeline.
		if moved && e.role == Writer && before.Timeline != 0 && found.Timeline != before.Timeline {
			return ErrEndpointServer
		}
		if !moved && next.settings == e.settings || e.state == gateway.Removed {
			continue
		}
		if err := insertRoute(ctx, tx, e.id, next, actor.Label, "The connection was edited"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE dbshift.endpoints SET epoch = $2, problem = '' WHERE id = $1", e.id, next.epoch); err != nil {
			return err
		}
	}
	return nil
}

// PromotedReaders returns open readers whose server was no standby when it was
// last measured.
func (s *Store) PromotedReaders(ctx context.Context) ([]Endpoint, error) {
	return list[Endpoint](ctx, s, selectEndpoints+`
		JOIN dbshift.server_status m ON m.connection_id = c.id
		WHERE e.role = 'reader' AND r.state = 'open' AND m.measured_at > r.created_at AND m.measured->'server'->>'in_recovery' = 'false'`)
}

// AckRoute records that the gateway follows a route. A removed endpoint is
// forgotten then; the audit log keeps what happened to it.
func (s *Store) AckRoute(ctx context.Context, id string, epoch int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var unused *string
		err := tx.QueryRow(ctx, `
			DELETE FROM dbshift.endpoints e USING dbshift.route_epochs r
			WHERE e.id = $1 AND e.epoch = $2 AND r.endpoint_id = e.id AND r.epoch = e.epoch AND r.state = 'removed'
			RETURNING e.pool_secret_id::text`, id, epoch).Scan(&unused)
		if err == nil {
			if unused != nil {
				err = dropSecret(ctx, tx, *unused)
			}
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE dbshift.endpoints SET problem = '' WHERE id = $1 AND epoch = $2 AND problem <> ''", id, epoch); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE dbshift.route_epochs SET acked_at = now() WHERE endpoint_id = $1 AND epoch = $2 AND acked_at IS NULL", id, epoch)
		return err
	})
}

// SetRouteProblem records why the gateway does not follow a route.
func (s *Store) SetRouteProblem(ctx context.Context, id string, epoch int64, problem string) error {
	_, err := s.pool.Exec(ctx, "UPDATE dbshift.endpoints SET problem = $3 WHERE id = $1 AND epoch = $2 AND problem <> $3", id, epoch, problem)
	return err
}
