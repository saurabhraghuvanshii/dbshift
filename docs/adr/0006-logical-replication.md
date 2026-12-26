# ADR 0006: Logical replication

Status: proposed, awaiting owner review of Phase 06. Date: 2026-12-26.

## Decisions

**PostgreSQL copies the rows, DBShift does the rest.** One publication, slot and subscription per database. The subscription's own table copy takes a consistent snapshot of each table and joins it to the change stream without gaps. Writing our own would add risk and no benefit.

**`pg_dump`, `pg_restore` and `psql` copy the schema.** They are a new runtime dependency of the control plane. Nothing else rebuilds a PostgreSQL schema faithfully. Their major version must lie between the source's and the target's: an older one cannot read the source, and a newer one may use commands the target does not know. They get an address the allowlist has approved, no part of the control plane's environment, and the dump never touches the disk. `pg_restore` refuses to connect to a server newer than itself, so it only writes the script and `psql` runs it. PostgreSQL supports loading a dump into a newer version this way.

**DBShift creates the target databases, and refuses ones that exist.** Deleting single objects from someone's database could never be proven safe. A database is created under a name that holds the run's ID, gets a comment that says whose it is, and only then its real name. So an abort can always tell what is its own.

**Loading the schema is one transaction**, and a second comment marks it complete. A crash before that replaces the database, which cannot hold rows yet.

**Order matters:** publication, slot, subscription. PostgreSQL decodes changes with the publications that existed when they were made.

**Schema changes are detected, not blocked** (owner decision). DBShift stores a digest of every object when it copies the schema, and compares them about every 10 seconds. The alternative, event triggers on the source, would change the source and needs a superuser. A change is therefore noticed shortly after it happens, not prevented.

**A live run at `READY` is watched.** The worker repeats the `READY` step until the cutover. A lasting problem moves the run to `NEEDS_INTERVENTION`. This also closes a gap of Phase 05 for physical runs.

**Sequence values are copied again and again, and read back.** Only a copy made after the last write is final. Phase 12 must make that one after fencing, and must stop the repeated copy before the target accepts writes.

**A worker that takes over ends the sessions of the earlier one** on both servers. They carry the run's ID. PostgreSQL also refuses to drop a database that has a subscription, so a worker that wakes up late cannot remove a finished copy.

**The target finds the source's CA in PostgreSQL's default place**, `~/.postgresql/root.crt` of the user PostgreSQL runs as. libpq reads the CA from a file on the target, and DBShift cannot write files there without an agent.

**The password is hidden from error logs.** PostgreSQL logs statements that fail, so the subscription is created inside a block that reports errors without the statement.

## Consequences

- All indexes and constraints exist before the rows are copied. That is slower than building them afterwards.
- Any schema change means undoing it or starting again. Partitions that are created automatically count too.
