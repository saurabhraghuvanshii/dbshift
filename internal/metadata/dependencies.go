package metadata

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
)

// How a client reaches a server.
const (
	Direct     = "direct" // not through DBShift's gateway
	ViaGateway = "gateway"
	ViaPool    = "pool"
	Unclear    = "unclear"
)

// ConsumerKey tells one kind of client from another.
type ConsumerKey struct {
	Via        string `json:"via"`
	EndpointID string `json:"endpoint_id"`
	// Address is empty if it is hidden, or if a direct client uses the
	// server's own socket.
	Address netip.Addr `json:"address"`
	// Role is empty if only the gateway saw the client.
	Role        string `json:"role"`
	Database    string `json:"database"`
	Application string `json:"application"`
	Replication bool   `json:"replication"`
}

// Consumer is a kind of client with its number of open connections.
type Consumer struct {
	ConsumerKey
	Connections int `json:"connections"`
}

// ConsumerSample is who used a server at one moment.
type ConsumerSample struct {
	Consumers []Consumer
	ServerAt  time.Time
	// Opened is the server's own count of sessions, and Started when those in
	// the sample began. DBShift's own sessions are only in Opened.
	Opened         int64
	Started        []time.Time
	FullView       bool
	GatewayProblem string
}

const (
	maxConsumers = 1000 // for each server
	consumerAge  = 90 * 24 * time.Hour
	// StaleAfter is how long a client is expected to come back.
	StaleAfter = 7 * 24 * time.Hour
	// longestPause between two samples still counts as watching.
	longestPause = time.Minute
)

// saveConsumers adds a sample to what is known. The caller holds the server's
// status row.
func saveConsumers(ctx context.Context, tx pgx.Tx, connectionID string, s ConsumerSample) error {
	// Locked first, because removing an endpoint takes the same order.
	wanted, endpoints := []string{}, map[string]bool{"": true}
	for _, c := range s.Consumers {
		if c.EndpointID != "" {
			wanted = append(wanted, c.EndpointID)
		}
	}
	ids, err := tx.Query(ctx, "SELECT id::text FROM dbshift.endpoints WHERE id::text = ANY($1) ORDER BY id FOR KEY SHARE", wanted)
	if err != nil {
		return err
	}
	var id string
	if _, err := pgx.ForEachRow(ids, []any{&id}, func() error { endpoints[id] = true; return nil }); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM dbshift.consumers WHERE connection_id = $1 AND last_seen < now() - $2::interval", connectionID, consumerAge); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT via, coalesce(endpoint_id::text, ''), address, role, database, application, replication
		FROM dbshift.consumers WHERE connection_id = $1`, connectionID)
	if err != nil {
		return err
	}
	known := map[ConsumerKey]bool{}
	type place struct {
		endpoint string
		address  netip.Addr
	}
	named := map[place]bool{} // where the gateway's clients have a role
	add := func(key ConsumerKey) {
		known[key] = true
		if key.Via == ViaGateway && key.Role != "" {
			named[place{key.EndpointID, key.Address}] = true
		}
	}
	var key ConsumerKey
	var address *netip.Addr
	_, err = pgx.ForEachRow(rows, []any{&key.Via, &key.EndpointID, &address, &key.Role, &key.Database, &key.Application, &key.Replication}, func() error {
		key.Address = netip.Addr{}
		if address != nil {
			key.Address = *address
		}
		add(key)
		return nil
	})
	if err != nil {
		return err
	}
	for _, c := range s.Consumers {
		if c.Via == ViaGateway && c.Role != "" {
			named[place{c.EndpointID, c.Address}] = true
		}
	}

	batch := &pgx.Batch{}
	overflow, room := false, maxConsumers-len(known)
	for _, c := range s.Consumers {
		if !endpoints[c.EndpointID] {
			continue // removed meanwhile
		}
		// Most sessions without a role ended before the server was asked, but
		// were seen with it earlier.
		if c.Via == ViaGateway && c.Role == "" && named[place{c.EndpointID, c.Address}] {
			continue
		}
		if !known[c.ConsumerKey] {
			if room == 0 {
				overflow = true
				continue
			}
			room--
		}
		var address *netip.Addr
		if c.Address.IsValid() {
			address = &c.Address
		}
		batch.Queue(`
			INSERT INTO dbshift.consumers (connection_id, via, endpoint_id, address, role, database, application, replication, connections)
			VALUES ($1, $2, nullif($3, '')::uuid, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (connection_id, via, endpoint_id, address, role, database, application, replication)
			DO UPDATE SET connections = excluded.connections, last_seen = now()`,
			connectionID, c.Via, c.EndpointID, address, c.Role, c.Database, c.Application, c.Replication, c.Connections)
	}
	batch.Queue(`
		DELETE FROM dbshift.consumers c WHERE connection_id = $1 AND via = 'gateway' AND role = '' AND EXISTS (
			SELECT FROM dbshift.consumers n WHERE n.connection_id = $1 AND n.via = 'gateway' AND n.role <> ''
			AND n.endpoint_id = c.endpoint_id AND n.address = c.address)`, connectionID)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}

	var before struct {
		at       time.Time
		sessions int64
	}
	err = tx.QueryRow(ctx, "SELECT server_at, sessions_total FROM dbshift.consumer_coverage WHERE connection_id = $1", connectionID).Scan(&before.at, &before.sessions)
	first := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !first {
		return err
	}
	var opened, seen int64
	if !first {
		if opened = s.Opened - before.sessions; opened < 0 { // the server's statistics were reset
			opened = s.Opened
		}
		opened = max(opened-1, 0) // the measurement itself
		for _, started := range s.Started {
			if started.After(before.at) {
				seen++
			}
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO dbshift.consumer_coverage AS c (connection_id, server_at, sessions_total, full_view, gateway_problem, overflow_at)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $6 THEN now() END)
		ON CONFLICT (connection_id) DO UPDATE SET server_at = $2, sessions_total = $3, full_view = $4, gateway_problem = $5,
			overflow_at = CASE WHEN $6 THEN now() ELSE c.overflow_at END, opened = c.opened + $7, seen = c.seen + $8, sampled_at = now(),
			unwatched = c.unwatched + CASE WHEN now() - c.sampled_at > $9::interval THEN now() - c.sampled_at ELSE '0' END`,
		connectionID, s.ServerAt, s.Opened, s.FullView, s.GatewayProblem, overflow, opened, seen, longestPause)
	return err
}

// forgetConsumers starts over if a connection now leads to another address.
func forgetConsumers(ctx context.Context, tx pgx.Tx, id, host string, port int) error {
	for _, table := range []string{"consumers", "consumer_coverage"} {
		if _, err := tx.Exec(ctx, "DELETE FROM dbshift."+table+` WHERE connection_id =
			(SELECT id FROM dbshift.connections WHERE id = $1 AND (host, port) IS DISTINCT FROM ($2, $3::int))`, id, host, port); err != nil {
			return err
		}
	}
	return nil
}

// When something was last seen.
const (
	Connected = "connected" // in the latest sample
	Recent    = "recent"
	Stale     = "stale" // not within StaleAfter
	NeverSeen = "never"
)

// ConsumerRecord is a stored kind of client.
type ConsumerRecord struct {
	ID           int64  `json:"id"`
	ConnectionID string `json:"-"`
	Consumer
	EndpointName string    `json:"endpoint_name"`
	FirstSeen    time.Time `json:"first_seen"`
	LastSeen     time.Time `json:"last_seen"`
	State        string    `json:"state"`
	// Declared are the IDs of the dependencies that it fits.
	Declared []string `json:"declared"`
}

// DependencyInput is what someone declares. Empty fields fit everything.
type DependencyInput struct {
	ConnectionID string       `json:"connection_id"`
	Name         string       `json:"name"`
	Owner        string       `json:"owner"`
	Note         string       `json:"note"`
	Database     string       `json:"database"`
	Role         string       `json:"role"`
	Application  string       `json:"application"`
	Address      netip.Prefix `json:"address"`
}

// Dependency is a declared one.
type Dependency struct {
	ID string `json:"id"`
	DependencyInput
	CreatedAt time.Time  `json:"created_at"`
	State     string     `json:"state"`
	LastSeen  *time.Time `json:"last_seen"`
}

func (d DependencyInput) fits(c Consumer) bool {
	return (d.Database == "" || d.Database == c.Database) && (d.Role == "" || d.Role == c.Role) &&
		(d.Application == "" || d.Application == c.Application) && (!d.Address.IsValid() || d.Address.Contains(c.Address))
}

// Coverage says what the samples can and cannot show.
type Coverage struct {
	ConnectionID string `json:"-"`
	// Since is when watching began, and UnwatchedSeconds how long it was
	// interrupted since.
	Since            time.Time `json:"since"`
	SampledAt        time.Time `json:"sampled_at"`
	UnwatchedSeconds int64     `json:"unwatched_seconds"`
	// Opened sessions were counted by the server. Seen are those that lasted
	// until a sample.
	Opened         int64      `json:"opened"`
	Seen           int64      `json:"seen"`
	FullView       bool       `json:"full_view"`
	GatewayProblem string     `json:"gateway_problem"`
	OverflowAt     *time.Time `json:"overflow_at"`
}

// ServerUse is everything known about who uses one server.
type ServerUse struct {
	ConnectionID string `json:"connection_id"`
	Name         string `json:"name"`
	Purpose      string `json:"purpose"`
	Problem      string `json:"problem"`
	// Coverage is nil until the first sample.
	Coverage     *Coverage        `json:"coverage"`
	Consumers    []ConsumerRecord `json:"consumers"`
	Dependencies []Dependency     `json:"dependencies"`
}

// Uses lists who uses each server, or only the given one.
func (s *Store) Uses(ctx context.Context, connectionID string) ([]*ServerUse, error) {
	uses := []*ServerUse{}
	// One snapshot, so that the parts fit together.
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		byID := map[string]*ServerUse{}
		rows, err := tx.Query(ctx, `
			SELECT c.id::text, c.name, c.purpose, s.problem FROM dbshift.connections c JOIN dbshift.server_status s ON s.connection_id = c.id
			WHERE $1 = '' OR c.id::text = $1 ORDER BY c.purpose, c.name`, connectionID)
		if err != nil {
			return err
		}
		for rows.Next() {
			u := &ServerUse{Consumers: []ConsumerRecord{}, Dependencies: []Dependency{}}
			if err := rows.Scan(&u.ConnectionID, &u.Name, &u.Purpose, &u.Problem); err != nil {
				return err
			}
			byID[u.ConnectionID] = u
			uses = append(uses, u)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `
			SELECT connection_id::text, since, sampled_at, extract(epoch FROM unwatched)::bigint, opened, seen, full_view, gateway_problem, overflow_at
			FROM dbshift.consumer_coverage WHERE $1 = '' OR connection_id::text = $1`, connectionID)
		if err != nil {
			return err
		}
		coverages, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByPos[Coverage])
		if err != nil {
			return err
		}
		for _, c := range coverages {
			byID[c.ConnectionID].Coverage = c
		}
		rows, err = tx.Query(ctx, `
			SELECT d.id::text, d.connection_id::text, d.name, d.owner, d.note, d.database, d.role, d.application, d.address, d.created_at
			FROM dbshift.dependencies d WHERE $1 = '' OR d.connection_id::text = $1 ORDER BY d.name`, connectionID)
		if err != nil {
			return err
		}
		dependencies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (d Dependency, err error) {
			var address *netip.Prefix
			err = row.Scan(&d.ID, &d.ConnectionID, &d.Name, &d.Owner, &d.Note, &d.Database, &d.Role, &d.Application, &address, &d.CreatedAt)
			if address != nil {
				d.Address = *address
			}
			d.State = NeverSeen
			return d, err
		})
		if err != nil {
			return err
		}
		for _, d := range dependencies {
			byID[d.ConnectionID].Dependencies = append(byID[d.ConnectionID].Dependencies, d)
		}
		// Someone counts as connected only while the server is being watched.
		rows, err = tx.Query(ctx, `
			SELECT c.id, c.connection_id::text, c.via, coalesce(c.endpoint_id::text, ''), c.address, c.role, c.database, c.application,
			       c.replication, c.connections, coalesce(e.name, ''), c.first_seen, c.last_seen,
			       CASE WHEN c.last_seen < now() - $2::interval THEN 'stale'
			            WHEN c.connections > 0 AND c.last_seen >= v.sampled_at AND v.sampled_at > now() - $3::interval THEN 'connected' ELSE 'recent' END
			FROM dbshift.consumers c JOIN dbshift.consumer_coverage v USING (connection_id) LEFT JOIN dbshift.endpoints e ON e.id = c.endpoint_id
			WHERE $1 = '' OR c.connection_id::text = $1
			ORDER BY c.role, c.application, c.database, c.address, c.via, c.id`, connectionID, StaleAfter, longestPause)
		if err != nil {
			return err
		}
		consumers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c ConsumerRecord, err error) {
			var address *netip.Addr
			err = row.Scan(&c.ID, &c.ConnectionID, &c.Via, &c.EndpointID, &address, &c.Role, &c.Database, &c.Application,
				&c.Replication, &c.Connections, &c.EndpointName, &c.FirstSeen, &c.LastSeen, &c.State)
			if address != nil {
				c.Address = *address
			}
			c.Declared = []string{}
			return c, err
		})
		if err != nil {
			return err
		}
		order := map[string]int{NeverSeen: 0, Stale: 1, Recent: 2, Connected: 3}
		for _, c := range consumers {
			u := byID[c.ConnectionID]
			for i := range u.Dependencies {
				d := &u.Dependencies[i]
				if !d.fits(c.Consumer) {
					continue
				}
				c.Declared = append(c.Declared, d.ID)
				if order[c.State] > order[d.State] {
					d.State = c.State
				}
				if d.LastSeen == nil || c.LastSeen.After(*d.LastSeen) {
					seen := c.LastSeen
					d.LastSeen = &seen
				}
			}
			u.Consumers = append(u.Consumers, c)
		}
		return nil
	})
	if err == nil && connectionID != "" && len(uses) == 0 {
		err = ErrNotFound
	}
	return uses, err
}

// Declare records that something uses a server.
func (s *Store) Declare(ctx context.Context, actor auth.Principal, in DependencyInput, reason string) (id string, err error) {
	entry := Entry{Actor: actor, Action: "dependency.declare", Reason: reason, Detail: map[string]any{
		"connection_id": in.ConnectionID, "name": in.Name, "owner": in.Owner, "database": in.Database, "role": in.Role,
		"application": in.Application, "address": in.Address}}
	err = s.change(ctx, &entry, func(tx pgx.Tx) error {
		var address *netip.Prefix
		if in.Address.IsValid() {
			address = &in.Address
		}
		err := tx.QueryRow(ctx, `
			INSERT INTO dbshift.dependencies (connection_id, name, owner, note, database, role, application, address)
			SELECT id, $2, $3, $4, $5, $6, $7, $8 FROM dbshift.connections WHERE id = $1 RETURNING id::text`,
			in.ConnectionID, in.Name, in.Owner, in.Note, in.Database, in.Role, in.Application, address).Scan(&id)
		entry.Target = "dependency:" + id
		return err
	})
	return id, translate(err)
}

// Withdraw deletes a declared dependency.
func (s *Store) Withdraw(ctx context.Context, actor auth.Principal, id, reason string) error {
	entry := Entry{Actor: actor, Action: "dependency.withdraw", Target: "dependency:" + id, Reason: reason}
	return translate(s.change(ctx, &entry, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, "DELETE FROM dbshift.dependencies WHERE id = $1 RETURNING name", id).Scan(&name)
		entry.Detail = map[string]any{"name": name}
		return err
	}))
}
