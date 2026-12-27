import type { AlertRecord, Sample, ServerStatus, Slot } from "./types";

/** Counts alerts by severity, or "" if there are none. */
export function alertSummary(alerts: Pick<AlertRecord, "severity">[]): string {
  const critical = alerts.filter((a) => a.severity === "critical").length;
  const warning = alerts.length - critical;
  return [
    critical && `${critical} critical`,
    warning && `${warning} warning${warning === 1 ? "" : "s"}`,
  ]
    .filter(Boolean)
    .join(", ");
}

/** The largest known value, or null if none is known. */
export function largest(values: (number | null | undefined)[]): number | null {
  const known = values.filter((value) => value != null);
  return known.length > 0 ? Math.max(...known) : null;
}

/** What keeps WAL and what is behind, which are separate problems. */
export function serverSummary({ measured }: Pick<ServerStatus, "measured">) {
  if (!measured) return null;
  const { slots, senders, archive } = measured.server;
  return {
    kept: slots.length > 0 ? largest(slots.map((s) => s.retained_bytes)) : null,
    slots: slots.length,
    unused: slots.filter((s) => !s.active && !s.synced).length,
    readers: senders.length,
    behind: largest(senders.map((s) => s.replay_behind)),
    archive:
      archive.mode === "off"
        ? "Off"
        : archive.waiting === null
          ? "On"
          : `${archive.waiting} waiting`,
  };
}

export function slotState(slot: Slot): { bad: boolean; text: string } {
  if (slot.wal_status === "lost") return { bad: true, text: "Lost its WAL" };
  if (slot.wal_status === "unreserved")
    return { bad: true, text: "About to lose its WAL" };
  if (slot.active) return { bad: false, text: "In use" };
  if (slot.synced) return { bad: false, text: "Synced from the primary" };
  return { bad: true, text: "Not in use" };
}

export type Point = { at: number; value: number };

/**
 * Splits history into lines. Where a measurement is missing or a value is not
 * known the line breaks, so that nobody sees values that were never measured.
 */
export function segments(
  samples: Sample[],
  key: Exclude<keyof Sample, "at">,
  intervalSeconds: number,
): Point[][] {
  const lines: Point[][] = [];
  let last: number | null = null;
  for (const sample of samples) {
    const value = sample[key];
    const at = Date.parse(sample.at);
    if (value === null) {
      last = null;
      continue;
    }
    if (last === null || at - last > intervalSeconds * 2500) lines.push([]);
    lines.at(-1)!.push({ at, value });
    last = at;
  }
  return lines;
}

/** A round upper end for an axis of bytes: 1, 2 or 5 times 1, 10 or 100. */
export function niceBytes(value: number): number {
  let unit = 1024;
  while (value > unit * 1000) unit *= 1024;
  for (const step of [1, 2, 5, 10, 20, 50, 100, 200, 500, 1000])
    if (value <= step * unit) return step * unit;
  return value;
}
