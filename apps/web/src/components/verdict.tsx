import type { Migration } from "@/lib/types";

/** The compatibility result of a plan, never shown as more than it is. */
export function Verdict({ migration }: { migration: Migration }) {
  if (!migration.report) {
    return <span className="text-secondary">Not checked</span>;
  }
  if (migration.report_stale) {
    return <span className="text-warn">! Out of date</span>;
  }
  return migration.report.verdict === "blocked" ? (
    <span className="text-bad">✕ Blocked</span>
  ) : (
    <span className="text-good">✓ Compatible</span>
  );
}
