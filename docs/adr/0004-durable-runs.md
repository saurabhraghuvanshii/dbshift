# ADR 0004: Durable runs

Status: proposed, awaiting owner review of Phase 04. Date: 2026-12-25.

## Decisions

**PostgreSQL holds the workflow; there is no workflow engine.** Runs, steps, approvals and events live in the metadata database, and workers inside the control plane claim them with `FOR UPDATE SKIP LOCKED`. This needs no new service. Several control planes can share the work.

**Leases and fencing tokens.** A worker holds a run for 15 seconds and keeps renewing. Each claim raises the run's token, and writes with an older one are refused. A frozen worker can still wake up in the middle of an outside action, so steps receive the token and must pass it to every system that can compare it. The gateway's route epochs (Phase 08) must do this.

**Begin, act, record; then reconcile.** The database cannot commit together with an outside effect. A step is therefore recorded as begun before it acts. If a record says begun but not done, the step must first find out what happened. "Unknown" stops the run for a person. Every step added later must implement this check.

**Only dry runs for now.** Phase 04 has no real work to do besides the preflight. A clearly marked dry run exercises everything built here without inventing results.

**Approval before bootstrap as well as before cutover.** Bootstrap replaces the target's contents, which cannot be undone.

**Resuming needs a new approval.** The first one was for the moment it was given.

**Admins may approve their own runs.** Otherwise an install with one person could not be used. The audit log shows both actions.

**Idempotency keys only for run commands.** `ARCHITECTURE.md` asks for them on every change. Creating connections and plans is already protected by unique names. Creating a token twice leaves a spare token, which can be revoked. Storing those responses would also mean storing secrets.

**The events table is the outbox.** Events commit with the change they describe. The stream reads that table every second, so nothing has to be delivered separately and a client can resume at any control plane.

**No `ROLLING_BACK` state yet.** Phase 13 adds it together with the rollback that gives it meaning.

## Dependencies

None added.
