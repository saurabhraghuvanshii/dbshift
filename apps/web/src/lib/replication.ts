import type { Replication } from "./types";

/** Sums up a measurement. What could not be measured is never called good. */
export function replicationState(m: Replication): {
  level: "good" | "busy" | "bad";
  text: string;
} {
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
