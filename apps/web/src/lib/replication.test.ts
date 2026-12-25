import { expect, test } from "vitest";
import { copyProgress, replicationState } from "./replication";
import type { Replication } from "./types";

const sender = { state: "streaming", replay_behind: 0, replay_delay_ms: null };
const healthy: Replication = {
  measured_at: "2026-12-25T00:00:00Z",
  agent: { phase: "standby", error: "", copied_bytes: 0, total_bytes: 0 },
  agent_problem: "",
  source: {
    timeline: 1,
    position: "0/3000000",
    slot: { active: true, wal_status: "reserved", retained_bytes: 0 },
    sender,
  },
  source_problem: "",
  target: { timeline: 1, replayed: "0/3000000" },
  target_problem: "",
  problem: "",
};

test("only a connected, measured pair is good", () => {
  expect(replicationState(healthy).level).toBe("good");
  for (const change of [
    { problem: "Different timelines" },
    { source: null, source_problem: "Unreachable" },
    { target: null, target_problem: "Unreachable" },
    { source: { ...healthy.source!, sender: null } },
    { source: { ...healthy.source!, sender: { ...sender, state: "catchup" } } },
    { agent: { ...healthy.agent!, phase: "copying" as const }, target: null },
    { agent: null, target: null, agent_problem: "Unreachable" },
  ]) {
    expect(replicationState({ ...healthy, ...change }).level).not.toBe("good");
  }
});

test("copy progress never passes its total", () => {
  const agent = { ...healthy.agent!, phase: "copying" as const };
  expect(copyProgress(agent)).toBeNull();
  expect(copyProgress({ ...agent, copied_bytes: 30, total_bytes: 20 })).toEqual(
    { copied: 30, total: 30 },
  );
  expect(copyProgress(healthy.agent)).toBeNull();
});
