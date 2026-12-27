# ADR 0007: WAL and lag observability

Status: proposed, awaiting owner review of Phase 07. Date: 2026-12-27.

## Decisions

**Every registered server is measured, not only those in a run.** A slot that a forced abort left behind belongs to no run, and is the most dangerous kind. The price is one short connection to each server about every 15 seconds.

**A collector inside the control plane, coordinated by the metadata database.** Each measurement is claimed with a token, like runs are, so several control planes share the work and a slow one cannot overwrite newer results. Editing a connection also raises the token.

**Kept WAL and lag have separate numbers, limits, alerts and charts.** They have different causes and remedies. `SAFETY.md` asks for this.

**Unknown is never zero.** A value the role may not read is null, a gap in a chart stays a gap, and no rate is computed across another server, another timeline, a promotion or a long pause.

**DBShift reports unused slots and never deletes them.** There is no button for it either: a safe one needs proof of who owns the slot, and an approval.

**An unreachable server keeps its open alerts.** Failing to look does not show that a problem is over.

**People set the WAL limit.** PostgreSQL has no function for free disk space. Only the agent knows it, and a source has none. An agent on the source would be a change of architecture.

**During a physical run, the agent decides which login to use for the target.** Before the swap it is the target's own, afterwards the source's. While neither is certain, the server is skipped, so no password goes to the wrong server.

**A day of history in the metadata database.** This changes ADR 0005, which left all history to Phase 16. Rates and trends need some. Long-term metrics remain for Phase 16, with Prometheus.

**The charts are plain SVG.** No new dependencies.

## Consequences

- One server adds up to 5,760 small rows a day. Older ones are deleted with each measurement.
- Nobody is notified outside the console and the log yet. A webhook would need its own decision about secrets and allowed addresses.
- Servers that log connections (`log_connections`) log DBShift's.
