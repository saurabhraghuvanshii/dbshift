// Package postgres talks to the databases being migrated.
package postgres

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

// TLS modes. There is no "encrypt but do not verify" mode, because it would
// send the password to whoever answers.
const (
	TLSVerifyFull = "verify-full"
	TLSDisable    = "disable" // loopback only
)

const discoverTimeout = 10 * time.Second

// Params says how to reach a server.
type Params struct {
	Host     string
	Port     int
	Database string
	Username string
	Password secret.Value
	TLSMode  string
	CACert   string // PEM; empty means the system roots
	// App is the application name. Empty means "dbshift".
	App string
}

// Problem is a connection failure that is safe to show to users.
type Problem struct {
	Code    string
	Message string
	Err     error
}

func (p *Problem) Error() string { return p.Code + ": " + p.Err.Error() }
func (p *Problem) Unwrap() error { return p.Err }

// Database is one database on a server.
type Database struct {
	Name      string `json:"name"`
	SizeBytes *int64 `json:"size_bytes"` // nil when the role may not read it
}

// Finding is something an operator should know before planning a migration.
type Finding struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Discovery is what a server reported about itself.
type Discovery struct {
	SystemIdentifier string `json:"system_identifier"`
	Version          string `json:"version"`
	VersionNumber    int    `json:"version_number"`
	InRecovery       bool   `json:"in_recovery"`
	// Timeline changes when a server is promoted. It is 0 for a standby.
	Timeline            int        `json:"timeline"`
	TLS                 bool       `json:"tls"`
	WALLevel            string     `json:"wal_level"`
	MaxWALSenders       int        `json:"max_wal_senders"`
	MaxReplicationSlots int        `json:"max_replication_slots"`
	RoleSuperuser       bool       `json:"role_superuser"`
	RoleReplication     bool       `json:"role_replication"`
	Databases           []Database `json:"databases"`
	DatabasesTruncated  bool       `json:"databases_truncated"`
	Findings            []Finding  `json:"findings"`
	// Certificate is the one the server showed, nil without TLS.
	Certificate *x509.Certificate `json:"-"`
}

const maxDatabases = 1000

// ParseCA checks a PEM bundle.
func ParseCA(pem string) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(pem)) {
		return nil, errors.New("no certificate found")
	}
	return pool, nil
}

func (p Params) config(policy destination.Policy) (*pgx.ConnConfig, error) {
	// The fixed string keeps user input out of the connection string parser.
	// Everything it or the environment might set is replaced below.
	cfg, err := pgx.ParseConfig("host=invalid sslmode=disable")
	if err != nil {
		return nil, err
	}
	cfg.Host, cfg.Port = p.Host, uint16(p.Port)
	cfg.Database, cfg.User, cfg.Password = p.Database, p.Username, p.Password.Reveal()
	cfg.Fallbacks, cfg.ValidateConnect, cfg.AfterConnect = nil, nil, nil
	cfg.ConnectTimeout = discoverTimeout
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	app := p.App
	if app == "" {
		app = "dbshift"
	}
	cfg.RuntimeParams = map[string]string{
		"application_name":              app,
		"default_transaction_read_only": "on",
		"statement_timeout":             "5000",
		"lock_timeout":                  "1000",
		// Objects created by others on the server must not shadow built-ins.
		"search_path": "pg_catalog",
	}

	switch p.TLSMode {
	case TLSVerifyFull:
		cfg.DialFunc = policy.DialContext
		cfg.TLSConfig = &tls.Config{ServerName: p.Host, MinVersion: tls.VersionTLS12}
		if p.CACert != "" {
			if cfg.TLSConfig.RootCAs, err = ParseCA(p.CACert); err != nil {
				return nil, err
			}
		}
	case TLSDisable:
		cfg.DialFunc = policy.DialLoopback
		cfg.TLSConfig = nil
	default:
		return nil, fmt.Errorf("unknown TLS mode %q", p.TLSMode)
	}
	return cfg, nil
}

// Discover connects and reads facts about a server without changing it.
// Failures are returned as *Problem.
func Discover(ctx context.Context, policy destination.Policy, params Params) (*Discovery, error) {
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()

	var found *Discovery
	err := inspect(ctx, policy, params, func(tx pgx.Tx) (err error) {
		found, err = read(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// inspect runs fn in a read-only transaction. Failures are returned as *Problem.
func inspect(ctx context.Context, policy destination.Policy, params Params, fn func(pgx.Tx) error) error {
	cfg, err := params.config(policy)
	if err != nil {
		return &Problem{"invalid_settings", "The connection settings are not valid.", err}
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return explain(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	// One snapshot, so that facts read by separate queries agree.
	options := pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}
	if err := pgx.BeginTxFunc(ctx, conn, options, fn); err != nil {
		return explain(err)
	}
	return nil
}

func read(ctx context.Context, tx pgx.Tx) (*Discovery, error) {
	d := &Discovery{Databases: []Database{}}
	var managed bool
	err := tx.QueryRow(ctx, `
		SELECT (SELECT system_identifier::text FROM pg_control_system()),
		       current_setting('server_version'),
		       current_setting('server_version_num')::int,
		       pg_is_in_recovery(),
		       CASE WHEN pg_is_in_recovery() THEN 0
		            ELSE ('x' || left(pg_walfile_name(pg_current_wal_lsn()), 8))::bit(32)::int END,
		       current_setting('wal_level'),
		       current_setting('max_wal_senders')::int,
		       current_setting('max_replication_slots')::int,
		       r.rolsuper, r.rolreplication,
		       current_setting('rds.extensions', true) IS NOT NULL
		FROM pg_roles r WHERE r.rolname = current_user`).Scan(
		&d.SystemIdentifier, &d.Version, &d.VersionNumber, &d.InRecovery, &d.Timeline, &d.WALLevel,
		&d.MaxWALSenders, &d.MaxReplicationSlots, &d.RoleSuperuser, &d.RoleReplication, &managed)
	if err != nil {
		return nil, err
	}
	if managed {
		return nil, &Problem{"unsupported_server", "This is an AWS RDS or Aurora server, which is not supported yet.", errors.New("rds.extensions is set")}
	}

	rows, err := tx.Query(ctx, `
		SELECT datname::text,
		       CASE WHEN has_database_privilege(oid, 'CONNECT') THEN pg_database_size(oid) END
		FROM pg_database WHERE NOT datistemplate ORDER BY datname LIMIT $1`, maxDatabases+1)
	if err != nil {
		return nil, err
	}
	databases, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Database])
	if err != nil {
		return nil, err
	}
	if len(databases) > maxDatabases {
		databases, d.DatabasesTruncated = databases[:maxDatabases], true
	}
	d.Databases = append(d.Databases, databases...)
	var secured *tls.Conn
	if secured, d.TLS = tx.Conn().PgConn().Conn().(*tls.Conn); d.TLS {
		d.Certificate = secured.ConnectionState().PeerCertificates[0]
	}
	d.Findings = findings(d)
	return d, nil
}

func findings(d *Discovery) []Finding {
	list := []Finding{}
	add := func(when bool, code, message string) {
		if when {
			list = append(list, Finding{code, message})
		}
	}
	add(d.RoleSuperuser, "superuser", "This role is a superuser. Use a role with only the privileges the migration needs.")
	add(!d.RoleReplication && !d.RoleSuperuser, "no_replication_privilege", "This role cannot start replication.")
	add(!d.TLS, "no_tls", "This connection is not encrypted. DBShift allows that only on this machine.")
	add(d.InRecovery, "standby", "This server is a standby, so it is read-only.")
	add(d.WALLevel == "minimal", "wal_level_minimal", "wal_level is minimal, which rules out replication.")
	add(d.WALLevel == "replica", "wal_level_replica", "wal_level is replica, which allows physical but not logical replication.")
	return list
}

// explain turns a driver error into fixed text. Server messages are not passed
// on: the server is untrusted and may echo sensitive values.
func explain(err error) *Problem {
	var problem *Problem
	var pgErr *pgconn.PgError
	var unknownCA x509.UnknownAuthorityError
	var wrongHost x509.HostnameError
	var badCert *tls.CertificateVerificationError
	fail := func(code, message string) *Problem { return &Problem{code, message, err} }

	switch {
	case errors.As(err, &problem):
		return problem
	case errors.As(err, &wrongHost):
		return fail("tls_failed", "The server certificate does not match the host name.")
	case errors.As(err, &unknownCA):
		return fail("tls_failed", "The server certificate is not signed by a trusted CA.")
	case errors.As(err, &badCert):
		return fail("tls_failed", "The server certificate is not valid.")
	case strings.Contains(err.Error(), "server refused TLS connection"):
		return fail("tls_failed", "The server does not accept TLS connections.")
	case errors.As(err, &pgErr):
		switch pgErr.Code {
		case "28P01", "28000":
			return fail("invalid_credentials", "The server rejected the username or password.")
		case "3D000":
			return fail("database_missing", "The database does not exist.")
		case "42501":
			return fail("insufficient_privilege", "This role may not read the information DBShift needs.")
		}
		return fail("server_error", "The server returned an error (SQLSTATE "+sqlState(pgErr.Code)+").")
	// A name can have several addresses. If an allowed one answered, its error
	// above says more than the fact that another was blocked.
	case errors.Is(err, destination.ErrBlocked):
		return fail("destination_blocked", "This address is not on the allowlist of database destinations.")
	case errors.Is(err, context.DeadlineExceeded):
		return fail("timeout", "The server did not answer in time.")
	}
	return fail("unreachable", "Could not connect to the server.")
}

func sqlState(code string) string {
	valid := len(code) == 5 && strings.Trim(code, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
	if !valid {
		return "unknown"
	}
	return code
}
