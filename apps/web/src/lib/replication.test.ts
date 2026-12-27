import { expect, test } from "vitest";
import {
  copyProgress,
  databaseState,
  replicationState,
  total,
  worst,
} from "./replication";
import type { LogicalDatabase, Replication } from "./types";

const sender = {
  state: "streaming",
  sent_behind: 0,
  write_behind: 0,
  flush_behind: 0,
  replay_behind: 0,
  replay_delay_ms: null,
};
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

const database: LogicalDatabase = {
  name: "app",
  source: {
    position: "0/3000000",
    slot: { active: true, wal_status: "reserved", retained_bytes: 10 },
    sender,
    confirmed_behind: 0,
  },
  source_problem: "",
  target: {
    working: true,
    tables: 2,
    ready_tables: 2,
    apply_errors: 0,
    copy_errors: 0,
  },
  target_problem: "",
  problem: "",
};

test("a database is good only if it is copied, connected and measured", () => {
  expect(databaseState(database).level).toBe("good");
  for (const change of [
    { problem: "The subscription is gone" },
    { source: null, source_problem: "Unreachable" },
    { target: null, target_problem: "Unreachable" },
    { target: null },
    { target: { ...database.target!, working: false } },
    { target: { ...database.target!, ready_tables: 1 } },
    { source: { ...database.source!, sender: null } },
  ]) {
    expect(databaseState({ ...database, ...change }).level).not.toBe("good");
  }
});

test("a run is as good as its worst database, and unknown is not zero", () => {
  const good = databaseState(database);
  const busy = databaseState({ ...database, target: null });
  const bad = databaseState({ ...database, problem: "x" });
  expect(worst([good, bad, busy])).toBe(bad);
  expect(worst([good, busy])).toBe(busy);
  expect(worst([]).level).toBe("bad");
  expect(total([1, 2])).toBe(3);
  expect(total([1, null])).toBeNull();
});
