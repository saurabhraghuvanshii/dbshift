# ADR 0003: Compatibility scanner

Status: proposed, awaiting owner review of Phase 03. Date: 2026-12-25.

## Decisions

**Collecting facts and judging them are separate.** `internal/postgres` reads a server into an inventory. `internal/preflight` compares two inventories and has no database access, so each rule can be tested without a server.

**Unknown means blocked when the fact is essential.** If DBShift cannot open a database or read a limit it depends on, the plan is blocked. Missing facts that only affect advice are warnings.

**Plans cannot be changed.** Phase 04 ties approval to exact plan contents, which is simpler if they never change. Plans are stored in the `migrations` table that Phase 04 will extend with state.

**Reports record which connection versions they used.** Editing a connection marks its reports as out of date.

**A different C library blocks physical replication.** Glibc and musl sort text differently, which would silently corrupt copied indexes.

**Large objects, unlogged tables and tables without a replica identity block logical replication.** PostgreSQL would accept them and then lose data or fail writes on the source.

**Checks run inside the request.** They are limited to 25 seconds, below the console proxy's 30-second limit. Phase 04 can move them to a background worker.

## Dependencies

No new Go or JavaScript packages. The tests use the official PostgreSQL 15.20, 16.16, 17.12 and 19.0 images, pinned by digest, and `psql`.
