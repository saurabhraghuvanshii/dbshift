package metadata

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

// ConnectionInput is everything needed to register a database server.
type ConnectionInput struct {
	Name     string
	Purpose  string
	Host     string
	Port     int
	Database string
	Username string
	Password secret.Value
	TLSMode  string
	CACert   string
	// AgentAddress is where a target's agent listens. ReplicationAddress is
	// how a target reaches a source, if not at Host and Port.
	AgentAddress       string
	ReplicationAddress string
}

// Params returns the settings used to connect.
func (in ConnectionInput) Params() postgres.Params {
	return postgres.Params{
		Host: in.Host, Port: in.Port, Database: in.Database, Username: in.Username,
		Password: in.Password, TLSMode: in.TLSMode, CACert: in.CACert,
	}
}

func (in ConnectionInput) auditDetail() map[string]any {
	return map[string]any{
		"name": in.Name, "purpose": in.Purpose, "host": in.Host, "port": in.Port,
		"database": in.Database, "username": in.Username, "tls_mode": in.TLSMode,
		"agent_address": in.AgentAddress, "replication_address": in.ReplicationAddress,
	}
}

// Connection is a registered server. It has no password field on purpose.
type Connection struct {
	ID                 string             `json:"id"`
	Name               string             `json:"name"`
	Purpose            string             `json:"purpose"`
	Adapter            string             `json:"adapter"`
	Host               string             `json:"host"`
	Port               int                `json:"port"`
	Database           string             `json:"database"`
	Username           string             `json:"username"`
	TLSMode            string             `json:"tls_mode"`
	CACert             string             `json:"ca_cert"`
	AgentAddress       string             `json:"agent_address"`
	ReplicationAddress string             `json:"replication_address"`
	Discovery          postgres.Discovery `json:"discovery"`
	DiscoveredAt       time.Time          `json:"discovered_at"`
	UpdatedAt          time.Time          `json:"updated_at"`
}

const selectConnections = `
	SELECT id::text, name, purpose, adapter, host, port, database, username, tls_mode, ca_cert,
	       agent_address, replication_address, discovery, discovered_at, updated_at
	FROM dbshift.connections `

// Connections lists registered servers by name.
func (s *Store) Connections(ctx context.Context) ([]Connection, error) {
	return list[Connection](ctx, s, selectConnections+"ORDER BY name")
}

// Connection returns one registered server.
func (s *Store) Connection(ctx context.Context, id string) (Connection, error) {
	rows, err := s.pool.Query(ctx, selectConnections+"WHERE id = $1", id)
	if err != nil {
		return Connection{}, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Connection])
	return c, translate(err)
}

// ConnectionParams returns the settings for connecting, password included.
func (s *Store) ConnectionParams(ctx context.Context, id string) (postgres.Params, error) {
	var p postgres.Params
	var secretID, keyID string
	var sealed []byte
	err := s.pool.QueryRow(ctx, `
		SELECT c.host, c.port, c.database, c.username, c.tls_mode, c.ca_cert, s.id::text, s.key_id, s.sealed
		FROM dbshift.connections c JOIN dbshift.secrets s ON s.id = c.secret_id WHERE c.id = $1`, id).Scan(
		&p.Host, &p.Port, &p.Database, &p.Username, &p.TLSMode, &p.CACert, &secretID, &keyID, &sealed)
	if err != nil {
		return postgres.Params{}, translate(err)
	}
	p.Password, err = s.box.Open(secretID, keyID, sealed)
	return p, err
}

func (s *Store) insertSecret(ctx context.Context, tx pgx.Tx, v secret.Value) (string, error) {
	id := secret.NewID()
	_, err := tx.Exec(ctx, "INSERT INTO dbshift.secrets (id, key_id, sealed) VALUES ($1, $2, $3)",
		id, s.box.KeyID(), s.box.Seal(id, v))
	return id, err
}

// CreateConnection registers a server that has just been discovered.
func (s *Store) CreateConnection(ctx context.Context, actor auth.Principal, in ConnectionInput, found *postgres.Discovery) (string, error) {
	var id string
	entry := Entry{Actor: actor, Action: "connection.create", Detail: in.auditDetail()}
	err := s.change(ctx, &entry, func(tx pgx.Tx) error {
		secretID, err := s.insertSecret(ctx, tx, in.Password)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO dbshift.connections
				(name, purpose, adapter, host, port, database, username, tls_mode, ca_cert, secret_id, discovery,
				 agent_address, replication_address)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id::text`,
			in.Name, in.Purpose, postgres.AdapterName, in.Host, in.Port, in.Database, in.Username,
			in.TLSMode, in.CACert, secretID, found, in.AgentAddress, in.ReplicationAddress).Scan(&id)
		entry.Target = "connection:" + id
		return err
	})
	return id, translate(err)
}

// ReplaceConnection overwrites a connection and its password together, so a
// stored password can never be sent to a newly entered address.
func (s *Store) ReplaceConnection(ctx context.Context, actor auth.Principal, id string, in ConnectionInput, found *postgres.Discovery) error {
	entry := Entry{Actor: actor, Action: "connection.update", Target: "connection:" + id, Detail: in.auditDetail()}
	return translate(s.change(ctx, &entry, func(tx pgx.Tx) error {
		var oldSecret string
		err := tx.QueryRow(ctx, "SELECT secret_id::text FROM dbshift.connections WHERE id = $1 FOR UPDATE", id).Scan(&oldSecret)
		if err != nil {
			return err
		}
		if err := refuseActiveRun(ctx, tx, "$1 IN (m.source_id, m.target_id)", id); err != nil {
			return err
		}
		if err := moveEndpoints(ctx, tx, actor, id, in, found); err != nil {
			return err
		}
		if err := forgetConsumers(ctx, tx, id, in.Host, in.Port); err != nil {
			return err
		}
		newSecret, err := s.insertSecret(ctx, tx, in.Password)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE dbshift.connections SET name = $2, purpose = $3, host = $4, port = $5, database = $6,
				username = $7, tls_mode = $8, ca_cert = $9, secret_id = $10, discovery = $11, agent_address = $12, replication_address = $13,
				discovered_at = now(), updated_at = now()
			WHERE id = $1`, id, in.Name, in.Purpose, in.Host, in.Port, in.Database, in.Username,
			in.TLSMode, in.CACert, newSecret, found, in.AgentAddress, in.ReplicationAddress); err != nil {
			return err
		}
		if err := measureAgain(ctx, tx, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM dbshift.secrets WHERE id = $1", oldSecret)
		return err
	}))
}

// SaveDiscovery stores a fresh discovery. It fails with ErrNotFound if the
// connection was changed or deleted since updatedAt.
func (s *Store) SaveDiscovery(ctx context.Context, actor auth.Principal, id string, updatedAt time.Time, found *postgres.Discovery) error {
	entry := Entry{Actor: actor, Action: "connection.discover", Target: "connection:" + id}
	return s.change(ctx, &entry, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE dbshift.connections SET discovery = $3, discovered_at = now()
			WHERE id = $1 AND updated_at = $2`, id, updatedAt, found)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

// DeleteConnection forgets a server and destroys its stored password. The
// server itself is not touched.
func (s *Store) DeleteConnection(ctx context.Context, actor auth.Principal, id, reason string) error {
	entry := Entry{Actor: actor, Action: "connection.delete", Target: "connection:" + id, Reason: reason}
	return translate(s.change(ctx, &entry, func(tx pgx.Tx) error {
		var secretID, name string
		err := tx.QueryRow(ctx, "DELETE FROM dbshift.connections WHERE id = $1 RETURNING secret_id::text, name", id).Scan(&secretID, &name)
		if err != nil {
			return err
		}
		entry.Detail = map[string]any{"name": name}
		_, err = tx.Exec(ctx, "DELETE FROM dbshift.secrets WHERE id = $1", secretID)
		return err
	}))
}
