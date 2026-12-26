import { Panel, Section } from "@/components/ui";
import { RunState } from "@/components/run-state";
import { formatTime } from "@/lib/format";
import { isWorking, stateNames, workingStates } from "@/lib/runs";
import type { Migration, Permission, Run } from "@/lib/types";
import { RunActions } from "./run-actions";

function explain(run: Run, logical: boolean): string {
  if (run.finished_at !== null) {
    if (run.state === "COMPLETED" && run.mode === "dry_run")
      return "Every step was gone through. No database was changed.";
    return run.last_error || `Ended ${formatTime(run.finished_at)}.`;
  }
  if (run.abort_requested) {
    if (run.last_error)
      return `Cannot finish the abort yet. ${run.last_error} Next attempt ${formatTime(run.next_attempt_at)}.`;
    return run.mode === "live"
      ? logical
        ? "Aborting: removing the databases from the target, and the replication slots and publications from the source…"
        : "Aborting: putting the original target back and removing the replication slot…"
      : "Aborting…";
  }
  if (run.state === "NEEDS_INTERVENTION") return run.last_error;
  if (run.needs_approval === "bootstrap")
    return "An approver must agree before anything is copied to the target.";
  if (run.needs_approval === "cutover" && run.mode === "live")
    return "The target follows the source. DBShift cannot cut over yet, so this continues until you abort.";
  if (run.needs_approval === "cutover")
    return "An approver must agree before writes move to the target.";
  if (run.last_error)
    return `${run.last_error} Next attempt ${formatTime(run.next_attempt_at)}.`;
  return "In progress.";
}

function Timeline({ run }: { run: Run }) {
  const at = run.resume_state || run.state;
  return (
    <ol
      aria-label="Steps"
      className="border-line bg-panel divide-line mt-3 divide-y rounded-lg border text-sm"
    >
      {workingStates.map((state) => {
        const step = run.steps.find((each) => each.state === state);
        const skipped = run.mode === "dry_run" && state !== "PREFLIGHT";
        const [mark, color, label] = step?.done_at
          ? skipped
            ? ["–", "text-secondary", ""]
            : ["✓", "text-good", "Done"]
          : state === at && run.state === "NEEDS_INTERVENTION"
            ? ["!", "text-warn", "Needs you"]
            : step && run.finished_at !== null
              ? ["✕", "text-bad", "Not finished"]
              : state === at
                ? ["›", "text-primary", "Current"]
                : ["·", "text-secondary", "Not started"];
        return (
          <li key={state} className="flex gap-3 px-4 py-3">
            <span aria-hidden="true" className={`${color} w-3 font-mono`}>
              {mark}
            </span>
            <span className="w-40 shrink-0">{stateNames[state]}</span>
            <span className="text-secondary min-w-0">
              {label}
              {step && step.attempts > 1 && `, ${step.attempts} attempts`}
              {step?.detail && `${label && ". "}${step.detail}`}
            </span>
          </li>
        );
      })}
    </ol>
  );
}

export function RunSection({
  migration,
  permissions,
}: {
  migration: Migration;
  permissions: Permission[];
}) {
  const { run } = migration;
  return (
    <Section
      title={
        !run ? "Run" : run.mode === "dry_run" ? "Latest dry run" : "Latest run"
      }
    >
      <Panel>
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <p className="text-base" role="status" aria-label="Run">
              <RunState
                state={run?.state ?? ""}
                waiting={
                  run?.mode === "live" && run.needs_approval === "cutover"
                    ? ""
                    : run?.needs_approval
                }
              />
            </p>
            <p className="text-secondary mt-1">
              {run
                ? explain(run, migration.strategy === "logical")
                : "A dry run practises the whole process, including approvals, without changing a database."}
            </p>
          </div>
          <RunActions migration={migration} permissions={permissions} />
        </div>
      </Panel>
      {run && (
        <>
          <Timeline run={run} />
          <details className="mt-3">
            <summary className="cursor-pointer text-sm font-medium">
              Events (
              {run.events.length === 200 ? "latest 200" : run.events.length})
            </summary>
            <ol
              aria-label="Events"
              className="border-line bg-panel mt-3 max-h-96 space-y-1 overflow-y-auto rounded-lg border p-4 text-xs"
            >
              {run.events.map((event) => (
                <li key={event.id} className="flex gap-3">
                  <time
                    dateTime={event.created_at}
                    className="text-secondary shrink-0 font-mono"
                  >
                    {new Date(event.created_at).toISOString().slice(11, 19)} UTC
                  </time>
                  <span className="min-w-0 break-words">
                    {event.kind === "state" && isWorking(event.state)
                      ? `Next step: ${stateNames[event.state]}`
                      : event.message}
                  </span>
                </li>
              ))}
            </ol>
          </details>
        </>
      )}
    </Section>
  );
}
