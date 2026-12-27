# ADR 0009: Pools, readers and drain

Status: proposed, awaiting owner review of Phase 09. Date: 2026-12-27.

## Decisions

**PgBouncer in front of the gateway, off by default** (D8). The gateway still copies bytes, so an epoch and a confirmation mean the same with and without a pool.

**A pool has its own port.** Turning one on changes nothing for applications that do not ask for it, and tools that need a real session keep one.

**The gateway runs one PgBouncer for each pool.** One pool's pause, limits or crash cannot touch another. If the gateway is killed, Linux ends its PgBouncers, so the next gateway finds the ports free.

**Pool and limits are part of the route.** They share its epochs, storage, history and reconciliation. A pool works without the control plane, like everything in the gateway.

**Closing pauses the pool first.** Then it stops taking connections, waits for the drain time and ends the rest. Applications in transaction mode notice only a delay.

**The state is read back after PAUSE.** Measured with 1.26.2: PAUSE works at once and outlives its connection, but never answers if someone resumes in the meantime.

**A closed route is confirmed when the gateway has no connections left, whatever the pool does.** Whether writes have stopped must not depend on PgBouncer.

**One role looks up password hashes.** The alternative was to store every application's password. Its own password is encrypted in the metadata database, but the gateway needs it in clear text, in files that only its user can read.

**Nothing below 1.26.2.** That release fixed ten vulnerabilities, among them ways to sign in without a password. There is no official image, so the lab builds it from the project's source, with its checksum pinned.

**Readers are endpoints that people create for a standby.** The gateway never chooses one, and never guesses from SQL. A primary cannot have a reader. If its standby is promoted, DBShift closes it, because it could then accept writes.

**An edit cannot move a writer to a promoted copy.** Its system identifier is the same, so the timeline is compared too. This closes a gap in Phase 08.

**After five failures in a row, connections are refused without trying.** One check a second finds out when the server is back.

**Nothing is ever repeated.** If a connection breaks during a transaction, the application gets an error and decides.

## Consequences

- New dependency: PgBouncer, a separate program (ISC licence).
- The gateway now uses `pgconn`, which was already part of the project, for PgBouncer's console. It still does not use the metadata database.
- With a pool, the gateway's machine holds decrypted traffic and a password.
- Protocol inspection beyond PgBouncer's numbers was left out. Nothing needs it yet.
