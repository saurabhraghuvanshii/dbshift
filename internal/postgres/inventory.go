package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
)

// MaxInventoryDatabases bounds how many databases one scan opens.
const MaxInventoryDatabases = 100

// Listing counts objects and names the first few.
type Listing struct {
	Count    int
	Examples []string
}

// Extension is an installed extension.
type Extension struct {
	Name    string
	Version string
}

// Collation is a sort order whose rules come from the operating system, ICU
// or PostgreSQL itself.
type Collation struct {
	Provider string // c = libc, i = ICU, b = built in
	Locale   string
	// Recorded is the version indexes were built with, and Actual the version
	// installed now. Empty means the platform does not report one.
	Recorded string
	Actual   string
}

// Key identifies a collation across servers, ignoring spelling differences
// such as en_US.UTF-8 and en_US.utf8.
func (c Collation) Key() string {
	name, charset, _ := strings.Cut(c.Locale, ".")
	return c.Provider + ":" + name + "." + strings.ToLower(strings.ReplaceAll(charset, "-", ""))
}

// Versioned reports whether sorting can change between platforms. C and POSIX
// compare bytes and never change.
func (c Collation) Versioned() bool {
	name, _, _ := strings.Cut(c.Locale, ".")
	return c.Provider != "b" && name != "C" && name != "POSIX"
}

// DatabaseInventory describes one database.
type DatabaseInventory struct {
	Name      string
	SizeBytes *int64
	Encoding  string
	Collation Collation
	// Unreadable says why the database could not be opened. If set, the fields
	// below are empty and mean nothing.
	Unreadable string

	CanCreate       bool
	Extensions      []Extension
	IndexCollations []Collation
	Tables          int
	LargestTable    string
	LargestBytes    int64
	UserObjects     int
	Sequences       int
	LargeObjects    int
	Owners          []string
	Tablespaces     []string

	NoIdentity        Listing
	Unlogged          Listing
	MaterializedViews Listing
	ForeignTables     Listing
	NotReadable       Listing
	NotOwned          Listing
	EventTriggers     Listing
}

// Inventory is everything the compatibility scanner knows about a server.
type Inventory struct {
	Discovery
	// Platform is the build target, such as x86_64-pc-linux-gnu.
	Platform string
	// Settings lacks any setting this role may not read.
	Settings              map[string]string
	Roles                 []string
	LoginRoles            []string
	CanCreateDatabases    bool
	CanCreateSubscription bool
	UsedSlots             int
	UsedSenders           int
	PreparedTransactions  int
	Subscriptions         Listing
	Tablespaces           []string
	LastArchived          *time.Time
	LastArchiveFailure    *time.Time
	AvailableExtensions   map[string][]string
	Collations            map[string]Collation
	Contents              []DatabaseInventory
}

// Database returns the named database, or nil.
func (i *Inventory) Database(name string) *DatabaseInventory {
	for n := range i.Contents {
		if i.Contents[n].Name == name {
			return &i.Contents[n]
		}
	}
	return nil
}

var inventorySettings = []string{
	"archive_command", "archive_library", "archive_mode", "block_size", "data_checksums", "full_page_writes",
	"max_active_replication_origins", "max_connections", "max_locks_per_transaction",
	"max_logical_replication_workers", "max_prepared_transactions", "max_replication_slots",
	"max_wal_senders", "max_worker_processes", "segment_size", "shared_preload_libraries", "wal_block_size",
	"wal_keep_size", "wal_level", "wal_log_hints", "wal_segment_size",
}

// TakeInventory reads a server and each of its databases without changing
// them. A database it cannot open is reported in the result, not as an error.
func TakeInventory(ctx context.Context, policy destination.Policy, params Params) (*Inventory, error) {
	inv := &Inventory{}
	err := inspect(ctx, policy, params, func(tx pgx.Tx) error { return inv.readServer(ctx, tx) })
	if err != nil {
		return nil, err
	}
	if len(inv.Contents) > MaxInventoryDatabases {
		return nil, &Problem{"too_many_databases", "This server has more than 100 databases, which is more than DBShift can check.", errors.New("too many databases")}
	}
	for i := range inv.Contents {
		database := &inv.Contents[i]
		if database.Unreadable != "" {
			continue
		}
		each := params
		each.Database = database.Name
		err := inspect(ctx, policy, each, func(tx pgx.Tx) error { return database.read(ctx, tx) })
		if ctx.Err() != nil {
			return nil, explain(ctx.Err())
		}
		var problem *Problem
		if errors.As(err, &problem) {
			database.Unreadable = problem.Message
		}
	}
	return inv, nil
}

func (i *Inventory) readServer(ctx context.Context, tx pgx.Tx) error {
	discovery, err := read(ctx, tx)
	if err != nil {
		return err
	}
	i.Discovery = *discovery

	i.Settings = map[string]string{}
	rows, err := tx.Query(ctx, "SELECT name, setting FROM pg_settings WHERE name = ANY($1)", inventorySettings)
	if err != nil {
		return err
	}
	var name, value string
	if _, err := pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		i.Settings[name] = value
		return nil
	}); err != nil {
		return err
	}

	// pg_create_subscription exists from PostgreSQL 16; before that only a
	// superuser can create subscriptions.
	err = tx.QueryRow(ctx, `
		SELECT coalesce(substring(version() FROM ' on ([^ ,]+)'), ''),
		       ARRAY(SELECT rolname::text FROM pg_roles WHERE rolname !~ '^pg_' ORDER BY 1),
		       ARRAY(SELECT rolname::text FROM pg_roles WHERE rolname !~ '^pg_' AND rolcanlogin ORDER BY 1),
		       r.rolsuper OR r.rolcreatedb,
		       r.rolsuper OR EXISTS (SELECT FROM pg_roles s WHERE s.rolname = 'pg_create_subscription' AND pg_has_role(s.oid, 'USAGE')),
		       (SELECT count(*) FROM pg_replication_slots),
		       (SELECT count(*) FROM pg_stat_replication),
		       (SELECT count(*) FROM pg_prepared_xacts),
		       (SELECT count(*) FROM pg_subscription),
		       ARRAY(SELECT subname::text FROM pg_subscription ORDER BY 1 LIMIT 20),
		       ARRAY(SELECT spcname::text FROM pg_tablespace WHERE spcname NOT IN ('pg_default', 'pg_global') ORDER BY 1),
		       (SELECT last_archived_time FROM pg_stat_archiver),
		       (SELECT last_failed_time FROM pg_stat_archiver)
		FROM pg_roles r WHERE r.rolname = current_user`).Scan(
		&i.Platform, &i.Roles, &i.LoginRoles, &i.CanCreateDatabases, &i.CanCreateSubscription,
		&i.UsedSlots, &i.UsedSenders, &i.PreparedTransactions, &i.Subscriptions.Count, &i.Subscriptions.Examples,
		&i.Tablespaces, &i.LastArchived, &i.LastArchiveFailure)
	if err != nil {
		return err
	}

	i.AvailableExtensions = map[string][]string{}
	rows, err = tx.Query(ctx, "SELECT name::text, version FROM pg_available_extension_versions ORDER BY 1, 2")
	if err != nil {
		return err
	}
	if _, err := pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		i.AvailableExtensions[name] = append(i.AvailableExtensions[name], value)
		return nil
	}); err != nil {
		return err
	}
	if err := i.readDatabases(ctx, tx); err != nil {
		return err
	}
	return i.readCollations(ctx, tx)
}

func (i *Inventory) readDatabases(ctx context.Context, tx pgx.Tx) error {
	// The ICU locale column was renamed in PostgreSQL 17, so read it by name.
	rows, err := tx.Query(ctx, `
		SELECT d.datname::text,
		       CASE WHEN has_database_privilege(d.oid, 'CONNECT') THEN pg_database_size(d.oid) END,
		       pg_encoding_to_char(d.encoding)::text, d.datlocprovider::text,
		       coalesce(j->>'datlocale', j->>'daticulocale', d.datcollate),
		       coalesce(d.datcollversion, ''), coalesce(pg_database_collation_actual_version(d.oid), ''),
		       CASE WHEN NOT d.datallowconn THEN 'The database does not accept connections.'
		            WHEN NOT has_database_privilege(d.oid, 'CONNECT') THEN 'This role may not connect to the database.'
		            ELSE '' END
		FROM pg_database d, to_jsonb(d) j
		WHERE NOT d.datistemplate ORDER BY 1 LIMIT $1`, MaxInventoryDatabases+1)
	if err != nil {
		return err
	}
	i.Contents, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (DatabaseInventory, error) {
		var d DatabaseInventory
		err := row.Scan(&d.Name, &d.SizeBytes, &d.Encoding, &d.Collation.Provider, &d.Collation.Locale,
			&d.Collation.Recorded, &d.Collation.Actual, &d.Unreadable)
		return d, err
	})
	return err
}

func (i *Inventory) readCollations(ctx context.Context, tx pgx.Tx) error {
	i.Collations = map[string]Collation{}
	for _, database := range i.Contents {
		i.Collations[database.Collation.Key()] = database.Collation
	}
	rows, err := tx.Query(ctx, `
		SELECT c.collprovider::text, coalesce(j->>'colllocale', j->>'colliculocale', c.collcollate, ''),
		       '', coalesce(pg_collation_actual_version(c.oid), '')
		FROM pg_collation c, to_jsonb(c) j WHERE c.collprovider IN ('c', 'i')`)
	if err != nil {
		return err
	}
	collations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Collation])
	for _, collation := range collations {
		i.Collations[collation.Key()] = collation
	}
	return err
}

// User objects are those outside system schemas that no extension created.
const userRelations = `
	WITH rel AS (
		SELECT c.*, format('%I.%I', n.nspname, c.relname) AS label
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' AND c.relpersistence <> 't'
		  AND NOT EXISTS (SELECT FROM pg_depend d
		                  WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
	)`

func (d *DatabaseInventory) read(ctx context.Context, tx pgx.Tx) error {
	err := tx.QueryRow(ctx, userRelations+`
		SELECT has_database_privilege(current_database(), 'CREATE'),
		       (SELECT count(*) FROM rel WHERE relkind IN ('r', 'p')),
		       coalesce((SELECT label FROM rel WHERE relkind = 'r' ORDER BY relpages DESC, label LIMIT 1), ''),
		       coalesce((SELECT pg_total_relation_size(oid) FROM rel WHERE relkind = 'r' ORDER BY relpages DESC, label LIMIT 1), 0),
		       (SELECT count(*) FROM rel) + (SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		            WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
		              AND NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = 'pg_proc'::regclass AND x.objid = p.oid AND x.deptype = 'e')),
		       (SELECT count(*) FROM rel WHERE relkind = 'S'),
		       (SELECT count(*) FROM pg_largeobject_metadata),
		       ARRAY(SELECT DISTINCT pg_get_userbyid(relowner)::text FROM rel ORDER BY 1),
		       ARRAY(SELECT DISTINCT s.spcname::text FROM pg_tablespace s
		             WHERE s.spcname NOT IN ('pg_default', 'pg_global')
		               AND (s.oid IN (SELECT reltablespace FROM rel)
		                    OR s.oid = (SELECT dattablespace FROM pg_database WHERE datname = current_database()))
		             ORDER BY 1)`).Scan(
		&d.CanCreate, &d.Tables, &d.LargestTable, &d.LargestBytes, &d.UserObjects, &d.Sequences,
		&d.LargeObjects, &d.Owners, &d.Tablespaces)
	if err != nil {
		return err
	}

	rows, err := tx.Query(ctx, "SELECT extname::text, extversion FROM pg_extension ORDER BY 1")
	if err != nil {
		return err
	}
	if d.Extensions, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Extension]); err != nil {
		return err
	}

	rows, err = tx.Query(ctx, userRelations+`
		SELECT DISTINCT c.collprovider::text, coalesce(j->>'colllocale', j->>'colliculocale', c.collcollate, ''),
		       coalesce(c.collversion, ''), coalesce(pg_collation_actual_version(c.oid), '')
		FROM rel JOIN pg_index x ON x.indrelid = rel.oid
		CROSS JOIN unnest(x.indcollation) AS used(oid)
		JOIN pg_collation c ON c.oid = used.oid, to_jsonb(c) j
		WHERE c.collprovider IN ('c', 'i') ORDER BY 1, 2`)
	if err != nil {
		return err
	}
	if d.IndexCollations, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Collation]); err != nil {
		return err
	}

	for _, query := range []struct {
		into *Listing
		sql  string
	}{
		// The default identity is the primary key, unless it is deferrable.
		{&d.NoIdentity, `SELECT label FROM rel WHERE relkind IN ('r', 'p') AND (relreplident = 'n'
			OR relreplident = 'd' AND NOT EXISTS (SELECT FROM pg_index x
				WHERE x.indrelid = rel.oid AND x.indisprimary AND x.indimmediate AND x.indisvalid)
			OR relreplident = 'i' AND NOT EXISTS (SELECT FROM pg_index x
				WHERE x.indrelid = rel.oid AND x.indisreplident AND x.indisvalid))`},
		{&d.Unlogged, "SELECT label FROM rel WHERE relkind = 'r' AND relpersistence = 'u'"},
		{&d.MaterializedViews, "SELECT label FROM rel WHERE relkind = 'm'"},
		{&d.ForeignTables, "SELECT label FROM rel WHERE relkind = 'f'"},
		{&d.NotReadable, `SELECT label FROM rel WHERE relkind IN ('r', 'p')
			AND NOT (has_table_privilege(oid, 'SELECT') AND has_schema_privilege(relnamespace, 'USAGE'))`},
		{&d.NotOwned, "SELECT label FROM rel WHERE relkind IN ('r', 'p') AND NOT pg_has_role(relowner, 'USAGE')"},
		{&d.EventTriggers, "SELECT evtname::text AS label FROM pg_event_trigger WHERE evtenabled <> 'D'"},
	} {
		err := tx.QueryRow(ctx, userRelations+`, found AS (`+query.sql+`)
			SELECT (SELECT count(*) FROM found), ARRAY(SELECT label::text FROM found ORDER BY 1 LIMIT 20)`).Scan(
			&query.into.Count, &query.into.Examples)
		if err != nil {
			return err
		}
	}
	return nil
}
