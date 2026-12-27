import { expect, test } from "vitest";
import { coverageLimits, dependencyGraph, impact } from "./dependencies";
import type { Consumer, Coverage, ServerUse } from "./types";

const consumer = (changes: Partial<Consumer>): Consumer => ({
  id: 1,
  via: "direct",
  endpoint_id: "",
  endpoint_name: "",
  address: "10.0.0.2",
  role: "app",
  database: "shop",
  application: "web",
  replication: false,
  connections: 1,
  first_seen: "2026-01-01T00:00:00Z",
  last_seen: "2026-01-01T00:00:00Z",
  state: "connected",
  declared: [],
  ...changes,
});
const dependency = {
  id: "d1",
  connection_id: "c",
  name: "Shop",
  owner: "",
  note: "",
  database: "",
  role: "app",
  application: "",
  address: "",
  created_at: "2026-01-01T00:00:00Z",
  state: "never" as const,
  last_seen: null,
};
const use = (changes: Partial<ServerUse>): ServerUse => ({
  connection_id: "c",
  name: "Primary",
  purpose: "source",
  problem: "",
  coverage: null,
  consumers: [],
  dependencies: [],
  ...changes,
});

test("clients are drawn as what they were declared as", () => {
  const graph = dependencyGraph(
    use({
      dependencies: [
        { ...dependency, state: "connected" },
        { ...dependency, id: "d2", name: "Yearly" },
      ],
      consumers: [
        consumer({ declared: ["d1"] }),
        consumer({ declared: ["d1"], via: "gateway", endpoint_name: "Main" }),
        consumer({ application: "", role: "bob", state: "stale" }),
        consumer({ application: "", role: "bob", state: "recent" }),
      ],
    }),
  );
  expect(graph.applications).toEqual([
    { key: "d1", label: "Shop", state: "connected", declared: true },
    { key: "seen:bob", label: "bob", state: "recent", declared: false },
    { key: "d2", label: "Yearly", state: "never", declared: true },
  ]);
  expect(graph.paths).toEqual(["Direct", "Main"]);
  expect(graph.edges).toEqual([
    { from: "d1", to: "Direct", state: "connected" },
    { from: "d1", to: "Main", state: "connected" },
    { from: "seen:bob", to: "Direct", state: "recent" },
  ]);
});

test("a graph that is too large says so and keeps what is in use", () => {
  const graph = dependencyGraph(
    use({
      consumers: [
        consumer({ application: "old", state: "stale", via: "unclear" }),
        consumer({ application: "a" }),
        consumer({ application: "b" }),
      ],
    }),
    2,
  );
  expect(graph.applications.map(({ label }) => label)).toEqual(["a", "b"]);
  expect(graph.hidden).toBe(1);
  expect(graph.paths).toEqual(["Direct"]);
});

test("limits are named only when they apply", () => {
  const now = new Date("2026-01-01T12:00:00Z");
  const coverage: Coverage = {
    since: "2026-01-01T00:00:00Z",
    sampled_at: "2026-01-01T11:59:50Z",
    unwatched_seconds: 0,
    opened: 10,
    seen: 10,
    full_view: true,
    gateway_problem: "",
    overflow_at: null,
  };
  expect(coverageLimits(coverage, "", now)).toEqual([]);
  expect(
    coverageLimits(
      {
        ...coverage,
        sampled_at: "2026-01-01T11:00:00Z",
        unwatched_seconds: 60,
        seen: 7,
        gateway_problem: "No gateway.",
        overflow_at: "2026-01-01T10:00:00Z",
      },
      "It is down.",
      now,
    ),
  ).toEqual([
    "The latest sample is from 2026-01-01 11:00 UTC. It is down.",
    "DBShift was not watching for 1 minute since it began.",
    "About 3 of 10 sessions ended before a sample could show them. Some may be of DBShift itself.",
    "No gateway.",
    "There were more than 1,000 kinds of clients. New ones were left out, last at 2026-01-01 10:00 UTC.",
  ]);
  // Without the right to see others, the counts mean nothing.
  expect(
    coverageLimits({ ...coverage, full_view: false, seen: 0 }, "", now),
  ).toHaveLength(1);
});

test("a plan's impact covers its databases, and clients of an unknown one", () => {
  const all = use({
    consumers: [
      consumer({ application: "web" }),
      consumer({ application: "web", address: "10.0.0.3" }),
      consumer({ application: "other", database: "hr" }),
      consumer({ application: "api", via: "pool", declared: ["d1"] }),
      consumer({
        application: "",
        role: "",
        database: "",
        via: "gateway",
        address: "10.0.0.9",
      }),
      consumer({ application: "tool", via: "unclear" }),
    ],
  });
  expect(impact(all, ["shop"])).toEqual({
    direct: ["web"],
    unclear: ["tool"],
    follows: ["api", "10.0.0.9"],
    undeclared: ["web", "10.0.0.9", "tool"],
  });
  expect(impact(all, null).direct).toEqual(["web", "other"]);
});
