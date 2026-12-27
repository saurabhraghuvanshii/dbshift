# ADR 0010: Dependency discovery

Status: proposed, awaiting owner review of Phase 10. Date: 2026-12-28.

## Decisions

**Samples of `pg_stat_activity`, together with the monitoring of Phase 07.** It uses the same connection every 15 seconds, so servers get no extra sign-in. The alternative, reading PostgreSQL's log with `log_connections`, would see every session, but needs a changed setting and access to files.

**The port tells whose session it is.** PostgreSQL shows the gateway as the client of everything the gateway carries. The gateway lists its sessions with both sides, so the port on its side of the connection finds the application. No traffic is read.

**Never guess "direct" or "proxied".** DBShift compares its own address and port with what the server shows for it. If they differ, something translates addresses, and matching by port is impossible. Sessions from the gateway's address are then "unclear", unless the gateway carried nothing at all at that time. Calling a proxied application direct is only a nuisance. The reverse would leave one behind at a cutover.

**The gateway remembers ended sessions for a minute,** at most 5,000. It is asked after the server, so it still knows every session that the server showed. If it does not answer, sessions from its address are left out and the page says so.

**The gateway is not sure about a pool's new connections for a second,** until PgBouncer was asked. They are left out of that sample instead of being taken for an application.

**PostgreSQL's own session counter measures what was missed.** The number of sessions that began between samples is compared with those that a sample showed.

**A client is a combination, not a session.** That keeps history small and names stable. The limit of 1,000 for each server protects against application names that change all the time.

**Declared and observed stay separate.** Matching happens when the page is read, so a changed declaration applies to history too.

## Left out

**eBPF and Cilium.** The roadmap calls the adapter optional. It needs Kubernetes, which comes in Phase 19, and could not be tested here. It would add short sessions, and names of pods instead of addresses.

## Consequences

- No new dependencies.
- The gateway's control API has a new read-only command. Whoever has its token can see addresses, and for pools also roles, of connected applications.
- Addresses and role names of applications are stored for up to 90 days.
