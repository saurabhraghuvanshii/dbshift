# Compatibility checks

A migration plan names a source, a target and a strategy. **Run checks** reads both servers and reports what could stop the migration. It changes nothing on either server.

- **Blocked:** at least one thing would make the migration fail or lose data, or DBShift could not read something it needs to know.
- **Compatible:** nothing was found that rules the plan out. This is not approval to cut over.
- **Out of date:** a connection was edited after the checks ran.

Plans cannot be edited, so a report always matches its plan. To change one, create a new plan.

## Strategies

|            | Physical                             | Logical                     |
| ---------- | ------------------------------------ | --------------------------- |
| What moves | The whole server                     | The databases you choose    |
| Versions   | Same major version                   | Same or newer major version |
| Platform   | Same processor and C library         | Any                         |
| Target     | Empty server, which will be replaced | Databases must not exist    |

DBShift supports PostgreSQL 15 to 19.

## What is checked

| Area                                                              | Physical             | Logical          |
| ----------------------------------------------------------------- | -------------------- | ---------------- |
| Server identity, primary or standby, versions                     | ✓                    | ✓                |
| Extensions and preloaded libraries                                | ✓                    | ✓                |
| Locales and sorting rules, including those used by indexes        | Differences block    | Differences warn |
| Text encoding, tablespaces                                        | ✓                    | ✓                |
| `wal_level`, free replication slots and connections, privileges   | ✓                    | ✓                |
| Storage layout and standby settings                               | ✓                    |                  |
| Readiness for `pg_rewind`                                         | ✓                    |                  |
| The target's agent and its free disk space                        | ✓                    |                  |
| Replica identity, unlogged tables, large objects, table ownership | Unlogged tables warn | ✓                |
| Materialized views, foreign tables, event triggers, sequences     |                      | ✓                |
| Triggers that fire for replicated changes, forced row security    |                      | ✓                |
| Roles that own objects, hold privileges or can log in             |                      | ✓                |
| Whether the target role may create the schema                     |                      | ✓                |
| A fitting `pg_dump`, `pg_restore` and `psql`                      |                      | ✓                |
| Certificates cover the gateway's name, if there is one            | ✓                    | ✓                |
| WAL archiving                                                     | ✓                    | ✓                |

## What is not checked

- **Free disk space on the source, and on targets without an agent.** PostgreSQL does not report it. The report shows how much data there is.
- **Whether backups exist or can be restored.** The report only shows whether WAL archiving works. Cutover will require a proven restore.
- **Whether the target can reach the source** and trusts its certificate. See [Logical runs](runs.md#logical-runs).
- **Whether an extension's own tables hold rows you need.** DBShift warns about such extensions, but does not copy their rows.
- **How long a migration will take.** DBShift does not guess.
- **Application queries**, and changes in behaviour between major versions.

Servers can change after the checks. Run them again before you act on a report.

## Privileges

```sql
-- On both servers
CREATE ROLE dbshift LOGIN REPLICATION PASSWORD '...';
GRANT pg_monitor TO dbshift;

-- For logical replication, on the source: the role that owns the tables
GRANT app_owner TO dbshift;
GRANT CREATE ON DATABASE app TO dbshift;

-- For logical replication, on the target (PostgreSQL 16 or newer)
ALTER ROLE dbshift CREATEDB;
GRANT pg_create_subscription TO dbshift;
GRANT app_owner TO dbshift; -- every role that owns objects
```

On the target, a superuser is needed instead if the target is PostgreSQL 15, if the databases use event triggers or extensions that only a superuser can create, or if objects belong to a role that does not own their schema. The checks say which.

Without `pg_monitor`, some settings are hidden. DBShift reports what it could not read instead of assuming it is fine. The role must be able to connect to every database that will move.

One scan covers at most 100 databases per server and 25 seconds in total.
