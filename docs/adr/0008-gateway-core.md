# ADR 0008: Gateway core

Status: proposed, awaiting owner review of Phase 08. Date: 2026-12-27.

## Decisions

**A transparent TCP proxy in Go, not HAProxy.** Epochs, acknowledgement and "no connection of an earlier route is left" are the point of the gateway, and would have to be built around HAProxy. No new dependencies.

**The gateway owns a file with its routes and needs nothing else.** It is written and synced before a route takes effect. A file that cannot be read stops the gateway: a guess could send writes to the wrong server. A lock on the directory prevents two gateways with the same state.

**Epochs are checked on both sides.** The metadata database compares and swaps, and the gateway refuses a lower epoch or different content for the same one. So a delayed command is harmless, and any number of control planes may send routes. A removed endpoint stays in the gateway's file for this reason.

**A confirmation means that earlier connections are gone.** Later phases rely on it before they move writes.

**A gateway that is ahead is a question for a person.** DBShift never raises an epoch by itself to win.

**An endpoint can lead only to a source, and editing a connection cannot change the server.** Anything else would be a cutover without fencing. The system identifier decides whether it is the same server.

**One endpoint for each database.** Two could lead writes of one database to two servers. Endpoints for readers come later and have to be asked for.

**Changes use epochs instead of an `Idempotency-Key`.** A repeated change names an old epoch and is refused; a repeated creation meets its own name.

**TLS is required as soon as either side is on another machine.** The gateway reads the first message for this and nothing after it.

**The control API is plain HTTP on this machine with a shared token.** Control plane and gateway therefore run on one machine for now. Mutual TLS, as for agents, can follow when they are separated.

## Consequences

- PostgreSQL sees the gateway's address. Rules in `pg_hba.conf` that depend on addresses must be reviewed.
- Closing an endpoint cuts transactions off. Draining is Phase 09.
- The gateway is a single point of failure until high availability is designed.
