import { expect, test } from "vitest";
import {
  alertSummary,
  largest,
  niceBytes,
  segments,
  serverSummary,
  slotState,
} from "./servers";
import type { Measured, Sample, Slot } from "./types";

const slot: Slot = {
  name: "a",
  type: "physical",
  database: "",
  active: false,
  synced: false,
  wal_status: "reserved",
  retained_bytes: 5000,
  safe_bytes: null,
  inactive_since: "2026-12-27T00:00:00Z",
};

test("alerts are counted by severity", () => {
  expect(alertSummary([])).toBe("");
  expect(
    alertSummary([
      { severity: "warning" },
      { severity: "critical" },
      { severity: "warning" },
    ]),
  ).toBe("1 critical, 2 warnings");
});

test("unknown is not zero", () => {
  expect(largest([null, undefined])).toBeNull();
  expect(largest([null, 0])).toBe(0);
});

test("a slot without a reader keeps WAL but has no lag", () => {
  const measured = {
    server: {
      slots: [slot],
      senders: [],
      archive: { mode: "on", waiting: 3 },
    },
  } as unknown as Measured;
  expect(serverSummary({ measured })).toEqual({
    kept: 5000,
    slots: 1,
    unused: 1,
    readers: 0,
    behind: null,
    archive: "3 waiting",
  });
  expect(serverSummary({ measured: null })).toBeNull();
});

test("only a slot that is in use or synced is fine", () => {
  expect(slotState(slot).bad).toBe(true);
  expect(slotState({ ...slot, active: true }).bad).toBe(false);
  expect(slotState({ ...slot, synced: true }).bad).toBe(false);
  expect(slotState({ ...slot, active: true, wal_status: "lost" }).bad).toBe(
    true,
  );
});

test("lines break where nothing was measured", () => {
  const sample = (second: number, kept_bytes: number | null): Sample => ({
    at: new Date(second * 1000).toISOString(),
    kept_bytes,
    behind_bytes: null,
    wal_dir_bytes: null,
    wal_per_second: null,
  });
  const samples = [
    sample(0, 1),
    sample(30, 2),
    sample(60, null),
    sample(90, 3),
    sample(300, 4),
  ];
  expect(
    segments(samples, "kept_bytes", 30).map((line) =>
      line.map(({ value }) => value),
    ),
  ).toEqual([[1, 2], [3], [4]]);
  expect(segments(samples, "behind_bytes", 30)).toEqual([]);
});

test("axes end at a round number", () => {
  expect(niceBytes(0)).toBe(1024);
  expect(niceBytes(3 * 1024 ** 2)).toBe(5 * 1024 ** 2);
  expect(niceBytes(1000 * 1024)).toBe(1000 * 1024);
  expect(niceBytes(1001 * 1024)).toBe(1024 ** 2);
});
