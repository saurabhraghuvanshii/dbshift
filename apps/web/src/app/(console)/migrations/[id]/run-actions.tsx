"use client";

import { useRef } from "react";
import { ReasonDialog } from "@/components/reason-dialog";
import { send } from "@/lib/send";
import type { Permission, Run } from "@/lib/types";

/** The buttons that act on a run. The server checks every one again. */
export function RunActions({
  id,
  run,
  permissions,
}: {
  id: string;
  run: Run | null;
  permissions: Permission[];
}) {
  // Kept until the server confirms, so that trying again after a lost answer
  // cannot repeat an action that did take effect.
  const key = useRef<string>(undefined);
  const act = async (action: string, body: object, form: FormData) => {
    key.current ??= crypto.randomUUID();
    const sent = await send(
      "POST",
      `/v1/migrations/${id}/${action}`,
      { ...body, reason: form.get("reason") },
      { "Idempotency-Key": key.current },
    );
    if (sent.ok) key.current = undefined;
    return sent;
  };

  const canWrite = permissions.includes("migrations:write");
  const active = run !== null && run.finished_at === null;
  const dry = run?.mode === "dry_run";
  return (
    <div className="flex flex-wrap gap-2">
      {active &&
        run.needs_approval !== "" &&
        run.subject &&
        !run.abort_requested &&
        permissions.includes("migrations:approve") && (
          <ReasonDialog
            trigger="Approve"
            title={
              run.needs_approval === "bootstrap"
                ? "Approve copying to the target?"
                : "Approve the cutover?"
            }
            confirm="Approve"
            onConfirm={(form) =>
              act(
                "approve",
                { gate: run.needs_approval, plan_hash: run.plan_hash },
                form,
              )
            }
          >
            <p className="text-sm">
              {dry
                ? "This is a dry run. Approving changes no database."
                : run.needs_approval === "bootstrap"
                  ? "Everything on the target server will be replaced."
                  : "Writes will move from the source to the target."}
            </p>
            <dl className="text-secondary space-y-2 text-sm">
              {(["source", "target"] as const).map((side) => {
                const server = run.subject?.[side];
                return (
                  <div key={side}>
                    <dt className="capitalize">{side}</dt>
                    <dd className="text-primary break-all">
                      {server?.name}, PostgreSQL {server?.version}
                      <br />
                      <span className="font-mono text-xs">
                        {server?.host}:{server?.port}, system{" "}
                        {server?.system_identifier}
                      </span>
                    </dd>
                  </div>
                );
              })}
              <div>
                <dt>Databases</dt>
                <dd className="text-primary max-h-40 overflow-y-auto font-mono text-xs break-all">
                  {run.subject.databases.join(", ")}
                </dd>
              </div>
              <div>
                <dt>Plan fingerprint</dt>
                <dd className="text-primary font-mono text-xs">
                  {run.plan_hash.slice(0, 16)}
                </dd>
              </div>
            </dl>
            <p className="text-secondary text-xs">
              The approval is used once and expires after an hour.
            </p>
          </ReasonDialog>
        )}
      {canWrite && active && run.state === "NEEDS_INTERVENTION" && (
        <ReasonDialog
          trigger="Resume"
          title="Resume this run?"
          confirm="Resume"
          onConfirm={(form) => act("resume", {}, form)}
        >
          <p className="text-secondary text-sm">
            Resume only after you have checked both servers. DBShift looks again
            at what the interrupted step did, and asks for approval first.
          </p>
        </ReasonDialog>
      )}
      {canWrite && active && run.can_abort && (
        <ReasonDialog
          trigger="Abort"
          title="Abort this run?"
          confirm="Abort run"
          onConfirm={(form) => act("abort", {}, form)}
        >
          <p className="text-secondary text-sm">
            The run ends and cannot be continued. You can start the plan again.
          </p>
        </ReasonDialog>
      )}
      {canWrite && !active && (
        <ReasonDialog
          trigger="Start dry run"
          title="Start a dry run?"
          confirm="Start"
          onConfirm={(form) => act("start", { mode: "dry_run" }, form)}
        >
          <p className="text-secondary text-sm">
            A dry run checks both servers, then goes through every step and
            approval without changing either one. Until it ends, the plan and
            its connections cannot be changed.
          </p>
        </ReasonDialog>
      )}
    </div>
  );
}
