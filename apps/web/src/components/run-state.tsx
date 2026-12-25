import { stateNames } from "@/lib/runs";
import type { Gate, RunStateName } from "@/lib/types";

/** Where a run is. Shape and words carry the meaning, not only color. */
export function RunState({
  state,
  waiting,
}: {
  state: RunStateName | "";
  waiting?: Gate;
}) {
  if (state === "") {
    return <span className="text-secondary">Not started</span>;
  }
  if (waiting) return <span className="text-warn">! Waiting for approval</span>;
  const name = stateNames[state];
  switch (state) {
    case "COMPLETED":
      return <span className="text-good">✓ {name}</span>;
    case "FAILED":
      return <span className="text-bad">✕ {name}</span>;
    case "NEEDS_INTERVENTION":
      return <span className="text-warn">! {name}</span>;
    case "ABORTED":
      return <span className="text-secondary">✕ {name}</span>;
    default:
      return <span>› {name}</span>;
  }
}
