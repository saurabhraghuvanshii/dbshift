import type { RunStateName } from "./types";

/** Every state a run can be in, as shown to people. */
export const stateNames: Record<RunStateName, string> = {
  PREFLIGHT: "Check servers",
  BOOTSTRAP: "Copy data",
  SYNCING: "Catch up",
  READY: "Ready",
  FENCING: "Stop source writes",
  FINAL_VALIDATION: "Final validation",
  PROMOTING: "Promote target",
  ROUTING: "Switch routes",
  VERIFYING: "Verify",
  COMPLETED: "Completed",
  FAILED: "Failed",
  ABORTED: "Aborted",
  NEEDS_INTERVENTION: "Needs intervention",
};

/** The states with a step, in order. Matches internal/workflow. */
export const workingStates = [
  "PREFLIGHT",
  "BOOTSTRAP",
  "SYNCING",
  "READY",
  "FENCING",
  "FINAL_VALIDATION",
  "PROMOTING",
  "ROUTING",
  "VERIFYING",
] as const satisfies readonly RunStateName[];

export function isWorking(state: RunStateName): boolean {
  return workingStates.some((each) => each === state);
}
