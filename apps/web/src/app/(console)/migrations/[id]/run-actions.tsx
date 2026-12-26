"use client";

import { useRef } from "react";
import { ReasonDialog } from "@/components/reason-dialog";
import { send } from "@/lib/send";
import type { Migration, Permission } from "@/lib/types";

/** The buttons that act on a run. The server checks every one again. */
export function RunActions({
  migration: { id, run, strategy, databases, target_name },
  permissions,
}: {
  migration: Migration;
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
  const logical = strategy === "logical";
  const dry = run?.mode === "dry_run";
  return (
    <div className="flex flex-wrap gap-2">
      {active &&
        run.needs_approval !== "" &&
        run.subject &&
        (dry || run.needs_approval === "bootstrap") &&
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
                  ? logical
                    ? "DBShift creates these databases on the target, and a publication and a replication slot for each on the source. Until you abort, do not change the source's schema, and do not write to the new databases."
                    : "Everything on the target server will be replaced by a copy of the whole source server. The original is kept beside it until the run ends."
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
            {dry
              ? "The run ends and cannot be continued. You can start the plan again."
              : logical
                ? "Replication ends. DBShift drops the databases it created on the target, with everything in them, and removes its replication slots and publications from the source. The source's own data is not touched."
                : "Replication ends. DBShift deletes the copy, puts the target's original data back, and removes the replication slot from the source. The source's own data is not touched."}
          </p>
        </ReasonDialog>
      )}
      {canWrite &&
        active &&
        run.abort_requested &&
        !run.abort_forced &&
        run.last_error !== "" && (
          <ReasonDialog
            trigger="End without cleaning up"
            title="End without cleaning up?"
            confirm="End run"
            onConfirm={(form) => act("abort", { force: true }, form)}
          >
            <p className="text-sm">
              DBShift tries once more, then ends the run whatever happens.
              Someone then has to clean up by hand. A replication slot left on
              the source makes it keep WAL until its disk is full.
            </p>
            <p className="text-secondary font-mono text-xs break-all">
              dbshift_{run.id.replaceAll("-", "")}
              {logical && "_1, _2, …"}
            </p>
          </ReasonDialog>
        )}
      {canWrite && !active && (
        <ReasonDialog
          trigger="Start migration"
          title="Start the migration?"
          confirm="Start"
          onConfirm={(form) => act("start", { mode: "live" }, form)}
        >
          <p className="text-sm">
            DBShift checks both servers, then waits for an approver before it{" "}
            {logical
              ? `creates ${databases.join(", ")} on ${target_name} and copies the rows.`
              : `replaces everything on ${target_name} with a copy of the source.`}
          </p>
          <p className="text-secondary text-sm">
            {logical
              ? "The source's schema must not change during the run."
              : "It needs dbshift-agent on the target."}{" "}
            The copy then follows the source until you abort: cutover is not
            available yet.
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
