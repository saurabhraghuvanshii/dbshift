import type { LogicalDatabase, Replication } from "./types";

export type State = { level: "good" | "busy" | "bad"; text: string };

/** Sums up a measurement. What could not be measured is never called good. */
export function replicationState(m: Replication): State {
  if (m.problem) return { level: "bad", text: m.problem };
  if (m.agent?.phase === "copying")
    return { level: "busy", text: "Copying the source" };
  if (m.agent?.phase === "swapping")
    return { level: "busy", text: "Starting the copy" };
  if (m.agent?.phase === "discarding")
    return { level: "busy", text: "Putting the original target back" };
  if (m.agent?.phase === "failed")
    return { level: "bad", text: m.agent.error || "The copy failed" };
  if (m.source_problem || m.target_problem)
    return { level: "bad", text: "Not everything could be measured" };
  if (!m.target) return { level: "busy", text: "The copy has not begun" };
  if (m.source?.sender?.state === "streaming")
    return { level: "good", text: "Streaming" };
  if (m.source?.sender)
    return { level: "busy", text: `Connected: ${m.source.sender.state}` };
  return { level: "bad", text: "The target is not connected to the source" };
}

/** How far a running copy is. PostgreSQL's estimate can be too low. */
export function copyProgress(
  agent: Replication["agent"],
): { copied: number; total: number } | null {
  if (agent?.phase !== "copying" || agent.total_bytes === 0) return null;
  return {
    copied: agent.copied_bytes,
    total: Math.max(agent.total_bytes, agent.copied_bytes),
  };
}

/** The same for one database of a logical run. */
export function databaseState(d: LogicalDatabase): State {
  if (d.problem) return { level: "bad", text: d.problem };
  if (d.source_problem || d.target_problem)
    return { level: "bad", text: "Not everything could be measured" };
  if (!d.target) return { level: "busy", text: "Preparing the database" };
  if (!d.target.working)
    return {
      level: "bad",
      text: "The target is not applying changes. Its PostgreSQL log says why",
    };
  if (d.target.ready_tables < d.target.tables)
    return {
      level: "busy",
      text: `Copying: ${d.target.ready_tables} of ${d.target.tables} tables done`,
    };
  if (d.source?.sender?.state === "streaming")
    return { level: "good", text: "Streaming" };
  return { level: "bad", text: "The target is not connected to the source" };
}

/** The state that most needs attention. */
export function worst(states: State[]): State {
  return (
    states.find(({ level }) => level === "bad") ??
    states.find(({ level }) => level === "busy") ??
    states[0] ?? { level: "bad", text: "Nothing was measured" }
  );
}

/** Adds up sizes. One that is not known makes the sum unknown. */
export function total(sizes: (number | null | undefined)[]): number | null {
  return sizes.reduce<number | null>(
    (sum, size) => (sum === null || size == null ? null : sum + size),
    0,
  );
}
