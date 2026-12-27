# ADR 0005: Physical replication

Status: proposed, awaiting owner review of Phase 05. Date: 2026-12-25.

## Decisions

**A small agent on the target** (owner decision D7). The alternatives were giving the control plane access to Docker or SSH, which is far more power than needed, or asking people to run `pg_basebackup` by hand, which cannot be made crash-safe.

**The agent owns the PostgreSQL process.** If systemd could restart the server in the middle of a swap, two programs would fight over one data directory.

**Copy beside the original, then swap.** The original stays untouched until a verified copy exists, and is kept until the run ends. This needs twice the disk space, but makes every abort possible. The data directory's parent must therefore be writable and on the same file system.

**The state on disk decides, not memory.** The agent records a phase before it acts. Renames are ordered so that the directories that exist show how far it was.

**The target keeps its own configuration.** The preflight compared the target's settings, and its paths and memory sizes fit its machine.

**Fencing tokens reach the agent.** It remembers the highest token of each run, also after a restart, so a worker that was replaced cannot start a copy or undo one.

**One replication slot per run, deleted only on abort.** The slot is named after the run, which proves ownership, and the abort is the approval that `SAFETY.md` asks for. A slot that has lost its WAL stops the run for a person.

**An abort ends only when everything is cleaned up**, unless a person forces it. An abort that quietly leaves a slot behind would fill the source's disk weeks later.

**The API refuses cutover approvals for live runs** until fencing and promotion exist (Phase 12).

**Measurements are taken on request and not stored.** At most one every two seconds per run, however many people watch. History belongs to Phase 16. (Changed by [ADR 0007](0007-wal-and-lag-observability.md): a day of history is kept.)

**The lost-write checker compares content, not counts.** Each write inserts a row and changes a balance in one transaction, so it also notices lost updates, altered rows and rejected writes that exist anyway.

## Dependencies

None added. The agent uses the `pg_basebackup`, `pg_verifybackup`, `pg_controldata` and `pg_ctl` that come with the target's PostgreSQL.
