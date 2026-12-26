package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
)

// SQLState returns the server's error code, or "" if err has none.
func SQLState(err error) string {
	var answer *pgconn.PgError
	if errors.As(err, &answer) {
		return answer.Code
	}
	return ""
}

func ident(name string) string { return pgx.Identifier{name}.Sanitize() }

// literal quotes a string for SQL. The connection's settings are DBShift's
// own, so standard_conforming_strings cannot be off unless the server insists.
func literal(text string) string {
	if strings.Contains(text, `\`) {
		return " E'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(text) + "'"
	}
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}

// DatabaseSpec is what must be the same when a database is created again.
type DatabaseSpec struct {
	Owner      string
	Encoding   string
	Provider   string
	Collate    string
	CType      string
	Locale     string
	ICURules   string
	Tablespace string
}

// ReadDatabaseSpec describes the connected database.
func ReadDatabaseSpec(ctx context.Context, policy destination.Policy, params Params) (d DatabaseSpec, err error) {
	err = inspect(ctx, policy, params, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT pg_get_userbyid(d.datdba)::text, pg_encoding_to_char(d.encoding)::text, d.datlocprovider::text, d.datcollate, d.datctype,
			       coalesce(j->>'datlocale', j->>'daticulocale', ''), coalesce(j->>'daticurules', ''), t.spcname::text
			FROM pg_database d JOIN pg_tablespace t ON t.oid = d.dattablespace, to_jsonb(d) j
			WHERE d.datname = current_database()`).Scan(
			&d.Owner, &d.Encoding, &d.Provider, &d.Collate, &d.CType, &d.Locale, &d.ICURules, &d.Tablespace)
	})
	return d, err
}

func (d DatabaseSpec) create(name string) (string, error) {
	sql := fmt.Sprintf("CREATE DATABASE %s TEMPLATE template0 OWNER %s ENCODING %s LC_COLLATE %s LC_CTYPE %s",
		ident(name), ident(d.Owner), literal(d.Encoding), literal(d.Collate), literal(d.CType))
	if d.Tablespace != "pg_default" { // naming even that one needs a privilege
		sql += " TABLESPACE " + ident(d.Tablespace)
	}
	switch d.Provider {
	case "c":
		return sql + " LOCALE_PROVIDER libc", nil
	case "i":
		sql += " LOCALE_PROVIDER icu ICU_LOCALE " + literal(d.Locale)
		if d.ICURules != "" {
			sql += " ICU_RULES " + literal(d.ICURules)
		}
		return sql, nil
	case "b":
		return sql + " LOCALE_PROVIDER builtin BUILTIN_LOCALE " + literal(d.Locale), nil
	}
	return "", fmt.Errorf("unknown locale provider %q", d.Provider)
}

// Ownership says whose a target database is.
type Ownership int

// A Preparing database may hold anything from nothing to a whole schema. A
// Prepared one has its complete schema.
const (
	Absent Ownership = iota
	Foreign
	Preparing
	Prepared
)

// Claim identifies a database that a run makes on the target. Temporary holds
// the run's id. The database has that name until it carries a comment that
// proves whose it is, so there is no moment at which that is unknown.
type Claim struct {
	Name, Temporary, RunID string
}

func (c Claim) comment(state Ownership) string {
	if state == Prepared {
		return "DBShift run " + c.RunID + ": schema complete"
	}
	return "DBShift run " + c.RunID + ": in preparation"
}

func (c Claim) state(ctx context.Context, conn *pgx.Conn) (Ownership, error) {
	var comment string
	err := conn.QueryRow(ctx, "SELECT coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database WHERE datname = $1", c.Name).Scan(&comment)
	switch {
	case err == nil && comment == c.comment(Prepared):
		return Prepared, nil
	case err == nil && comment == c.comment(Preparing):
		return Preparing, nil
	case err == nil:
		return Foreign, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return Absent, err
	}
	var temporary bool
	err = conn.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_database WHERE datname = $1)", c.Temporary).Scan(&temporary)
	if temporary {
		return Preparing, err
	}
	return Absent, err
}

// ReadClaim says whose the database is now.
func ReadClaim(ctx context.Context, policy destination.Policy, params Params, c Claim) (state Ownership, err error) {
	err = change(ctx, policy, params, func(conn *pgx.Conn) (err error) {
		state, err = c.state(ctx, conn)
		return err
	})
	return state, err
}

var errForeign = errors.New("the database belongs to someone else")

// RecreateDatabase makes an empty database, in place of one that this run had
// begun to prepare.
func RecreateDatabase(ctx context.Context, policy destination.Policy, params Params, c Claim, spec DatabaseSpec) error {
	create, err := spec.create(c.Temporary)
	if err != nil {
		return err
	}
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		if err := c.drop(ctx, conn, Preparing); err != nil {
			return err
		}
		for _, sql := range []string{
			create,
			"COMMENT ON DATABASE " + ident(c.Temporary) + " IS " + literal(c.comment(Preparing)),
			"ALTER DATABASE " + ident(c.Temporary) + " RENAME TO " + ident(c.Name),
		} {
			if _, err := conn.Exec(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	})
}

// drop removes what the run made, up to the given state. PostgreSQL itself
// refuses to drop a database that has a subscription or is in use.
func (c Claim) drop(ctx context.Context, conn *pgx.Conn, upTo Ownership) error {
	state, err := c.state(ctx, conn)
	if err != nil {
		return err
	}
	if state == Foreign || state > upTo {
		return &Problem{"database_exists", "The target already has a database named " + c.Name + ".", errForeign}
	}
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident(c.Temporary)); err != nil || state == Absent {
		return err
	}
	_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident(c.Name))
	if SQLState(err) == "55006" {
		return &Problem{"database_in_use", "Someone is connected to the database " + c.Name + " that DBShift made. It can be removed once they disconnect.", err}
	}
	return err
}

// MarkPrepared records on the target that a database has its schema.
func MarkPrepared(ctx context.Context, policy destination.Policy, params Params, c Claim) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		state, err := c.state(ctx, conn)
		if err != nil {
			return err
		}
		if state != Preparing {
			return &Problem{"database_changed", "Database " + c.Name + " was replaced while it was prepared.", errForeign}
		}
		_, err = conn.Exec(ctx, "COMMENT ON DATABASE "+ident(c.Name)+" IS "+literal(c.comment(Prepared)))
		return err
	})
}

// DropDatabase removes the run's database. One that is not the run's stays.
func DropDatabase(ctx context.Context, policy destination.Policy, params Params, c Claim) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		state, err := c.state(ctx, conn)
		if err != nil {
			return err
		}
		if state == Foreign {
			_, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident(c.Temporary))
			return err
		}
		return c.drop(ctx, conn, Prepared)
	})
}

// EndSessions ends the sessions of an earlier worker, which may not know yet
// that it was replaced.
func EndSessions(ctx context.Context, policy destination.Policy, params Params) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `
			SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity
			WHERE application_name = $1 AND usename = current_user AND pid <> pg_backend_pid()`, params.App)
		return err
	})
}

// Schema maps the name of every object to a digest of its definition. Owners
// and privileges are left out.
type Schema map[string]string

// Differences names the objects that are not the same in both, tables first.
func (s Schema) Differences(now Schema) []string {
	var found []string
	for name, digest := range now {
		if before, existed := s[name]; !existed {
			found = append(found, name+" (new)")
		} else if before != digest {
			found = append(found, name)
		}
	}
	for name := range s {
		if _, exists := now[name]; !exists {
			found = append(found, name+" (gone)")
		}
	}
	slices.SortFunc(found, func(a, b string) int {
		if table := strings.HasPrefix(a, "table "); table != strings.HasPrefix(b, "table ") {
			if table {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return found
}

// ReadSchema describes the connected database. An index that is still being
// built does not count yet, so REINDEX CONCURRENTLY is no change.
func ReadSchema(ctx context.Context, policy destination.Policy, params Params) (Schema, error) {
	schema := Schema{}
	err := inspect(ctx, policy, params, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '60s'"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, userRelations+`, spaces AS (
				SELECT * FROM pg_namespace n WHERE nspname !~ '^pg_' AND nspname <> 'information_schema'
				  AND NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = 'pg_namespace'::regclass AND x.objid = n.oid AND x.deptype = 'e'))
			SELECT name::text, md5(definition) FROM (
				SELECT 'schema ' || quote_ident(nspname) AS name, '' AS definition FROM spaces
				UNION ALL
				SELECT 'extension ' || quote_ident(extname), extversion FROM pg_extension
				UNION ALL
				SELECT CASE relkind WHEN 'v' THEN 'view ' WHEN 'm' THEN 'materialized view ' WHEN 'f' THEN 'foreign table '
				                    WHEN 'S' THEN 'sequence ' WHEN 'c' THEN 'type ' ELSE 'table ' END || label,
				       concat_ws(' ', relkind, relpersistence, relreplident, relrowsecurity, relforcerowsecurity, relispartition,
				           CASE WHEN relkind = 'p' THEN pg_get_partkeydef(rel.oid) END, pg_get_expr(relpartbound, rel.oid),
				           CASE WHEN relkind IN ('v', 'm') THEN pg_get_viewdef(rel.oid) END,
				           (SELECT string_agg(inhparent::regclass::text, ',' ORDER BY inhseqno) FROM pg_inherits WHERE inhrelid = rel.oid),
				           (SELECT concat_ws(' ', seqtypid::regtype, seqstart, seqincrement, seqmax, seqmin, seqcache, seqcycle)
				            FROM pg_sequence WHERE seqrelid = rel.oid),
				           (SELECT string_agg(concat_ws(' ', quote_ident(attname), format_type(atttypid, atttypmod), attnotnull, attidentity,
				                       attgenerated, attcollation::regcollation, pg_get_expr(adbin, adrelid)), ',' ORDER BY attnum)
				            FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
				            WHERE a.attrelid = rel.oid AND a.attnum > 0 AND NOT a.attisdropped AND relkind <> 'S'))
				FROM rel WHERE relkind IN ('r', 'p', 'v', 'm', 'f', 'S', 'c')
				UNION ALL
				SELECT 'constraint ' || quote_ident(conname) || ' on ' || label, concat_ws(' ', pg_get_constraintdef(c.oid), convalidated)
				FROM rel JOIN pg_constraint c ON c.conrelid = rel.oid
				UNION ALL
				SELECT 'index ' || indexrelid::regclass, concat_ws(' ', pg_get_indexdef(indexrelid), indisreplident)
				FROM rel JOIN pg_index i ON i.indrelid = rel.oid WHERE indisvalid
				UNION ALL
				SELECT 'trigger ' || quote_ident(tgname) || ' on ' || label, concat_ws(' ', pg_get_triggerdef(t.oid), tgenabled)
				FROM rel JOIN pg_trigger t ON t.tgrelid = rel.oid WHERE NOT tgisinternal
				UNION ALL
				SELECT 'rule ' || quote_ident(rulename) || ' on ' || label, concat_ws(' ', pg_get_ruledef(w.oid), ev_enabled)
				FROM rel JOIN pg_rewrite w ON w.ev_class = rel.oid WHERE rulename <> '_RETURN'
				UNION ALL
				SELECT 'policy ' || quote_ident(polname) || ' on ' || label,
				       concat_ws(' ', polcmd, polpermissive, pg_get_expr(polqual, polrelid), pg_get_expr(polwithcheck, polrelid))
				FROM rel JOIN pg_policy p ON p.polrelid = rel.oid
				UNION ALL
				SELECT 'function ' || p.oid::regprocedure, CASE WHEN prokind = 'a' THEN pg_get_function_result(p.oid) ELSE pg_get_functiondef(p.oid) END
				FROM pg_proc p JOIN spaces s ON s.oid = pronamespace
				WHERE NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = 'pg_proc'::regclass AND x.objid = p.oid AND x.deptype = 'e')
				UNION ALL
				SELECT 'type ' || format_type(t.oid, NULL), concat_ws(' ', typtype, format_type(nullif(typbasetype, 0), typtypmod), typnotnull, typdefault,
				       (SELECT string_agg(quote_literal(enumlabel), ',' ORDER BY enumsortorder) FROM pg_enum WHERE enumtypid = t.oid),
				       (SELECT string_agg(conname || ' ' || pg_get_constraintdef(oid), ',' ORDER BY conname) FROM pg_constraint WHERE contypid = t.oid))
				FROM pg_type t JOIN spaces s ON s.oid = typnamespace
				WHERE typtype IN ('d', 'e', 'r')
				  AND NOT EXISTS (SELECT FROM pg_depend x WHERE x.classid = 'pg_type'::regclass AND x.objid = t.oid AND x.deptype = 'e')
				UNION ALL
				SELECT 'statistics ' || quote_ident(nspname) || '.' || quote_ident(stxname), pg_get_statisticsobjdef(e.oid)
				FROM pg_statistic_ext e JOIN spaces s ON s.oid = stxnamespace
			) objects`)
		if err != nil {
			return err
		}
		var name string
		var digest *string
		_, err = pgx.ForEachRow(rows, []any{&name, &digest}, func() error {
			if digest != nil { // nil if the object was dropped just now
				schema[name] = *digest
			}
			return nil
		})
		return err
	})
	return schema, err
}

// ReplacePublication publishes every table of the connected database. It must
// come before the replication slot: PostgreSQL decodes changes with the
// publications that existed when they were made.
func ReplacePublication(ctx context.Context, policy destination.Policy, params Params, name string) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			// Partitions follow the table they belong to.
			rows, err := tx.Query(ctx, userRelations+"SELECT label FROM rel WHERE relkind IN ('r', 'p') AND NOT relispartition ORDER BY 1")
			if err != nil {
				return err
			}
			tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "DROP PUBLICATION IF EXISTS "+ident(name)); err != nil {
				return err
			}
			create := "CREATE PUBLICATION " + ident(name)
			if len(tables) > 0 {
				create += " FOR TABLE " + strings.Join(tables, ", ")
			}
			_, err = tx.Exec(ctx, create)
			return err
		})
	})
}

// DropPublication removes a publication if it exists.
func DropPublication(ctx context.Context, policy destination.Policy, params Params, name string) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "DROP PUBLICATION IF EXISTS "+ident(name))
		return err
	})
}

// slotPatience covers transactions that were open when the slot was asked
// for. PostgreSQL waits for them.
const slotPatience = 5 * time.Minute

// EnsureLogicalSlot creates a slot for the connected database, unless it
// already exists.
func EnsureLogicalSlot(ctx context.Context, policy destination.Policy, params Params, slot string) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		if _, err := conn.Exec(ctx, fmt.Sprintf("SET statement_timeout = %d", slotPatience.Milliseconds())); err != nil {
			return err
		}
		_, err := conn.Exec(ctx, `
			SELECT pg_create_logical_replication_slot($1, 'pgoutput')
			WHERE NOT EXISTS (SELECT FROM pg_replication_slots WHERE slot_name = $1)`, slot)
		if SQLState(err) == "57014" {
			return &Problem{"long_transaction", "A transaction that has been open for minutes keeps replication from starting. See pg_stat_activity on the source.", err}
		}
		return err
	})
}

// DropLogicalSlots removes a run's slot, and those that the run's subscription
// made to copy single tables. A slot stays in use for a moment after its
// subscription is gone.
func DropLogicalSlots(ctx context.Context, policy destination.Policy, params Params, slot string, subscription uint32, targetSystem string) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		copying := fmt.Sprintf("^pg_%d_sync_[0-9]+_%s$", subscription, targetSystem)
		for deadline := time.Now().Add(10 * time.Second); ; {
			_, err := conn.Exec(ctx, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1 OR slot_name ~ $2", slot, copying)
			if SQLState(err) != "55006" || time.Now().After(deadline) {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
	})
}

// EnsureSubscription makes the connected database follow a publication, unless
// it already does. The slot and the publication must exist. PostgreSQL then
// copies every table and goes on with the changes made since.
//
// PostgreSQL logs statements that fail, and this one holds a password. So it
// runs inside a block that reports the error without the statement.
func EnsureSubscription(ctx context.Context, policy destination.Policy, params Params, name, conninfo string) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		var exists bool
		err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_subscription WHERE subname = $1 AND "+here+")", name).Scan(&exists)
		if err != nil || exists {
			return err
		}
		if _, err := conn.Exec(ctx, "SELECT set_config('dbshift.conninfo', $1, false)", conninfo); err != nil {
			return err
		}
		_, err = conn.Exec(ctx, `
			DO $do$ BEGIN
				EXECUTE format('CREATE SUBSCRIPTION %1$I CONNECTION %2$L PUBLICATION %1$I WITH (create_slot = false, slot_name = %1$L)',
					`+literal(name)+`, current_setting('dbshift.conninfo'));
			EXCEPTION WHEN query_canceled OR others THEN
				RAISE EXCEPTION USING ERRCODE = SQLSTATE, MESSAGE = 'cannot create the subscription: ' || SQLERRM;
			END $do$`)
		return err
	})
}

const here = "subdbid = (SELECT oid FROM pg_database WHERE datname = current_database())"

// DropSubscription removes a subscription without asking the source to do
// anything, and returns its id, or 0 if there was none.
func DropSubscription(ctx context.Context, policy destination.Policy, params Params, name string) (id uint32, err error) {
	err = change(ctx, policy, params, func(conn *pgx.Conn) error {
		err := conn.QueryRow(ctx, "SELECT oid FROM pg_subscription WHERE subname = $1 AND "+here, name).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, sql := range []string{" DISABLE", " SET (slot_name = NONE)"} {
			if _, err := conn.Exec(ctx, "ALTER SUBSCRIPTION "+ident(name)+sql); err != nil {
				return err
			}
		}
		_, err = conn.Exec(ctx, "DROP SUBSCRIPTION "+ident(name))
		return err
	})
	return id, err
}

// Publisher is the source's side of one database's logical replication.
type Publisher struct {
	SystemIdentifier string  `json:"system_identifier"`
	InRecovery       bool    `json:"in_recovery"`
	Position         string  `json:"position"`
	Slot             *Slot   `json:"slot"`
	Sender           *Sender `json:"sender"`
	// ConfirmedBehind is how many bytes of WAL the target has not confirmed.
	// Everything it confirmed is committed and flushed there.
	ConfirmedBehind *int64 `json:"confirmed_behind"`
}

// ReadPublisher reads the source's side. reached says whether the target has
// confirmed everything up to position.
func ReadPublisher(ctx context.Context, policy destination.Policy, params Params, slot, position string) (p Publisher, reached bool, err error) {
	err = inspect(ctx, policy, params, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT (SELECT system_identifier::text FROM pg_control_system()), pg_is_in_recovery(),
			       CASE WHEN pg_is_in_recovery() THEN '0/0' ELSE pg_current_wal_lsn()::text END`).Scan(
			&p.SystemIdentifier, &p.InRecovery, &p.Position)
		if err != nil || p.InRecovery {
			return err
		}
		if p.Slot, p.Sender, err = readSlot(ctx, tx, slot); err != nil || p.Slot == nil {
			return err
		}
		err = tx.QueryRow(ctx, `
			SELECT greatest(pg_wal_lsn_diff($2::text::pg_lsn, confirmed_flush_lsn), 0)::bigint, coalesce(confirmed_flush_lsn >= $3::text::pg_lsn, false)
			FROM pg_replication_slots WHERE slot_name = $1`, slot, p.Position, position).Scan(&p.ConfirmedBehind, &reached)
		if errors.Is(err, pgx.ErrNoRows) {
			p.Slot, p.Sender = nil, nil
			return nil
		}
		return err
	})
	return p, reached, err
}

// Subscription is the target's side.
type Subscription struct {
	SystemIdentifier string `json:"system_identifier"`
	Enabled          bool   `json:"enabled"`
	// Working means that the process that applies changes runs right now.
	Working bool `json:"working"`
	Tables  int  `json:"tables"`
	// ReadyTables are copied and have caught up.
	ReadyTables int `json:"ready_tables"`
	// Errors are counted since the subscription was made. A restart of the
	// source also counts.
	ApplyErrors int64 `json:"apply_errors"`
	CopyErrors  int64 `json:"copy_errors"`
}

// ReadSubscription returns nil if the subscription does not exist.
func ReadSubscription(ctx context.Context, policy destination.Policy, params Params, name string) (*Subscription, error) {
	s := &Subscription{}
	err := inspect(ctx, policy, params, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT (SELECT system_identifier::text FROM pg_control_system()), s.subenabled,
			       EXISTS (SELECT FROM pg_stat_subscription w WHERE w.subid = s.oid AND w.relid IS NULL AND w.pid IS NOT NULL),
			       (SELECT count(*) FROM pg_subscription_rel r WHERE r.srsubid = s.oid),
			       (SELECT count(*) FROM pg_subscription_rel r WHERE r.srsubid = s.oid AND r.srsubstate = 'r'),
			       coalesce((SELECT (to_jsonb(e)->>'apply_error_count')::bigint FROM pg_stat_subscription_stats e WHERE e.subid = s.oid), 0),
			       coalesce((SELECT (coalesce(to_jsonb(e)->>'sync_error_count', to_jsonb(e)->>'sync_table_error_count'))::bigint
			                 FROM pg_stat_subscription_stats e WHERE e.subid = s.oid), 0)
			FROM pg_subscription s WHERE s.subname = $1 AND s.`+here, name).Scan(
			&s.SystemIdentifier, &s.Enabled, &s.Working, &s.Tables, &s.ReadyTables, &s.ApplyErrors, &s.CopyErrors)
		if errors.Is(err, pgx.ErrNoRows) {
			s = nil
			return nil
		}
		return err
	})
	return s, err
}

type sequence struct {
	name   string
	last   int64
	called bool
}

func readSequences(ctx context.Context, policy destination.Policy, params Params) ([]sequence, error) {
	var found []sequence
	err := inspect(ctx, policy, params, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, userRelations+"SELECT label FROM rel WHERE relkind = 'S' ORDER BY 1")
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		batch := &pgx.Batch{}
		found = make([]sequence, len(names))
		for i, name := range names {
			found[i].name = name
			batch.Queue("SELECT last_value, is_called FROM " + name).QueryRow(func(row pgx.Row) error {
				return row.Scan(&found[i].last, &found[i].called)
			})
		}
		return tx.SendBatch(ctx, batch).Close()
	})
	return found, err
}

// SyncSequences gives the target's sequences the values of the source's, reads
// them back to prove it, and returns how many there are. While the source is
// in use its sequences move on, so only a copy made after the last write is
// final.
func SyncSequences(ctx context.Context, policy destination.Policy, source, target Params) (int, error) {
	want, err := readSequences(ctx, policy, source)
	if err != nil {
		return 0, err
	}
	have, err := readSequences(ctx, policy, target)
	if err != nil {
		return 0, err
	}
	batch := &pgx.Batch{}
	for _, s := range want {
		if !slices.Contains(have, s) {
			batch.Queue("SELECT setval($1::text::regclass, $2::bigint, $3::boolean)", s.name, s.last, s.called)
		}
	}
	if batch.Len() == 0 {
		return len(want), nil
	}
	if err := change(ctx, policy, target, func(conn *pgx.Conn) error { return conn.SendBatch(ctx, batch).Close() }); err != nil {
		return 0, err
	}
	if have, err = readSequences(ctx, policy, target); err != nil {
		return 0, err
	}
	for _, s := range want {
		if !slices.Contains(have, s) {
			return 0, &Problem{"sequence", "A sequence on the target did not keep its value: " + s.name + ".", errors.New("something else changes the sequence")}
		}
	}
	return len(want), nil
}
