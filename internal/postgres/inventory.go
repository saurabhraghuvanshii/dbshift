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
	// AlwaysTriggers also fire for replicated changes.
	AlwaysTriggers Listing
	// ForcedRLS tables hide rows even from their owner.
	ForcedRLS Listing
	// Uncomparable tables identify rows by all columns, but have a column
	// whose values cannot be compared.
	Uncomparable Listing
	// Misplaced objects belong to a role that may not create objects in their
	// schema by right of ownership.
	Misplaced Listing
	// ExtensionData are extensions that keep rows of their own.
	ExtensionData Listing
	Publications  Listing
	// Grantees are roles mentioned in privileges and policies.
	Grantees []string
	// Settings are names of settings made for this database.
	Settings []string
}

// Inventory is everything the compatibility scanner knows about a server.
type Inventory struct {
	Discovery
	// Platform is the build target, such as x86_64-pc-linux-gnu.
	Platform string
	// Settings lacks any setting this role may not read.
	Settings   map[string]string
	Roles      []string
	LoginRoles []string
	// SettableRoles are those the connected role may act as.
	SettableRoles         []string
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
	// SuperuserExtensions are those only a superuser may create.
	SuperuserExtensions []string
	Collations          map[string]Collation
	Contents            []DatabaseInventory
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
	"log_min_duration_statement", "log_statement",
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
	// superuser can create subscriptions. The SET privilege is new there too.
	err = tx.QueryRow(ctx, `
		SELECT coalesce(substring(version() FROM ' on ([^ ,]+)'), ''),
		       ARRAY(SELECT rolname::text FROM pg_roles WHERE rolname !~ '^pg_' ORDER BY 1),
		       ARRAY(SELECT rolname::text FROM pg_roles WHERE rolname !~ '^pg_' AND rolcanlogin ORDER BY 1),
		       ARRAY(SELECT rolname::text FROM pg_roles s WHERE pg_has_role(s.oid,
		           CASE WHEN current_setting('server_version_num')::int < 160000 THEN 'MEMBER' ELSE 'SET' END) ORDER BY 1),
		       ARRAY(SELECT DISTINCT name::text FROM pg_available_extension_versions WHERE superuser AND NOT trusted ORDER BY 1),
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
		&i.Platform, &i.Roles, &i.LoginRoles, &i.SettableRoles, &i.SuperuserExtensions, &i.CanCreateDatabases, &i.CanCreateSubscription,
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

// Everyone who owns something that a schema dump contains. Objects of the
// bootstrap superuser are missing from pg_shdepend, so the common kinds are
// read from their own catalogs.
const objectOwners = `
	SELECT datdba FROM pg_database WHERE datname = current_database()
	UNION SELECT relowner FROM rel
	UNION SELECT nspowner FROM pg_namespace n WHERE nspname !~ '^pg_' AND nspname <> 'information_schema'
		AND NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = 'pg_namespace'::regclass AND x.objid = n.oid AND x.deptype = 'e')
	UNION SELECT proowner FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE nspname !~ '^pg_' AND nspname <> 'information_schema'
		AND NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = 'pg_proc'::regclass AND x.objid = p.oid AND x.deptype = 'e')
	UNION SELECT typowner FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
		WHERE nspname !~ '^pg_' AND nspname <> 'information_schema' AND typtype IN ('d', 'e', 'r')
		AND NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = 'pg_type'::regclass AND x.objid = t.oid AND x.deptype = 'e')
	UNION SELECT refobjid FROM pg_shdepend s
		WHERE s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND s.refclassid = 'pg_authid'::regclass AND s.deptype = 'o'
		AND s.classid NOT IN ('pg_class'::regclass, 'pg_namespace'::regclass, 'pg_proc'::regclass, 'pg_type'::regclass,
			'pg_extension'::regclass, 'pg_publication'::regclass, 'pg_largeobject'::regclass)
		AND NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = s.classid AND x.objid = s.objid AND x.deptype = 'e')`

// Built-in types without an equality that replication could use.
const incomparable = "'{json,xml,point,line,lseg,box,path,polygon,circle}'::regtype[]"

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
		       ARRAY(SELECT DISTINCT pg_get_userbyid(o)::text AS name FROM (`+objectOwners+`) owners(o)
		             WHERE pg_get_userbyid(o) !~ '^pg_' ORDER BY 1),
		       ARRAY(SELECT DISTINCT pg_get_userbyid(refobjid)::text FROM pg_shdepend s
		             WHERE s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
		               AND s.refclassid = 'pg_authid'::regclass AND s.deptype IN ('a', 'r')
		               AND pg_get_userbyid(refobjid) !~ '^pg_' ORDER BY 1),
		       ARRAY(SELECT DISTINCT split_part(c, '=', 1) FROM pg_db_role_setting s, unnest(s.setconfig) c
		             WHERE s.setdatabase = (SELECT oid FROM pg_database WHERE datname = current_database()) ORDER BY 1),
		       ARRAY(SELECT DISTINCT s.spcname::text FROM pg_tablespace s
		             WHERE s.spcname NOT IN ('pg_default', 'pg_global')
		               AND (s.oid IN (SELECT reltablespace FROM rel)
		                    OR s.oid = (SELECT dattablespace FROM pg_database WHERE datname = current_database()))
		             ORDER BY 1)`).Scan(
		&d.CanCreate, &d.Tables, &d.LargestTable, &d.LargestBytes, &d.UserObjects, &d.Sequences,
		&d.LargeObjects, &d.Owners, &d.Grantees, &d.Settings, &d.Tablespaces)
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
		{&d.NotReadable, `SELECT label FROM rel WHERE relkind IN ('r', 'p', 'S')
			AND NOT (has_table_privilege(oid, 'SELECT') AND has_schema_privilege(relnamespace, 'USAGE'))`},
		{&d.NotOwned, "SELECT label FROM rel WHERE relkind IN ('r', 'p') AND NOT pg_has_role(relowner, 'USAGE')"},
		{&d.EventTriggers, "SELECT evtname::text AS label FROM pg_event_trigger WHERE evtenabled <> 'D'"},
		{&d.AlwaysTriggers, `SELECT format('%s on %s', tgname, label) AS label FROM rel JOIN pg_trigger t ON t.tgrelid = rel.oid
			WHERE t.tgenabled IN ('A', 'R') AND NOT t.tgisinternal`},
		{&d.ForcedRLS, "SELECT label FROM rel WHERE relkind IN ('r', 'p') AND relrowsecurity AND relforcerowsecurity"},
		{&d.Uncomparable, `SELECT DISTINCT label FROM rel JOIN pg_attribute a ON a.attrelid = rel.oid AND a.attnum > 0 AND NOT a.attisdropped
			JOIN pg_type t ON t.oid = a.atttypid LEFT JOIN pg_type b ON b.oid = t.typbasetype
			WHERE relkind IN ('r', 'p') AND relreplident = 'f' AND (coalesce(b.oid, t.oid) = ANY (` + incomparable + `)
				OR coalesce(b.typelem, t.typelem) = ANY (` + incomparable + `) AND coalesce(b.typcategory, t.typcategory) = 'A')`},
		{&d.Misplaced, `SELECT label FROM rel JOIN pg_namespace n ON n.oid = relnamespace
			WHERE relkind NOT IN ('i', 'I', 't') AND NOT pg_has_role(relowner, nspowner, 'USAGE')
			UNION SELECT p.oid::regprocedure::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
			WHERE nspname !~ '^pg_' AND nspname <> 'information_schema' AND NOT pg_has_role(proowner, nspowner, 'USAGE')
			AND NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = 'pg_proc'::regclass AND x.objid = p.oid AND x.deptype = 'e')`},
		{&d.ExtensionData, "SELECT extname::text AS label FROM pg_extension WHERE extconfig IS NOT NULL"},
		{&d.Publications, "SELECT pubname::text AS label FROM pg_publication"},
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
