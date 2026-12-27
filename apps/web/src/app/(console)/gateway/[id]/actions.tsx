"use client";

import { useRouter } from "next/navigation";
import Link from "next/link";
import { ReasonDialog } from "@/components/reason-dialog";
import { buttonStyle, Field, inputStyle } from "@/components/ui";
import { send } from "@/lib/send";
import type { Endpoint } from "@/lib/types";

export function EndpointActions({
  endpoint: { id, name, epoch, state, settings },
  active,
}: {
  endpoint: Endpoint;
  /** Connections open now, if the gateway says. */
  active: number | undefined;
}) {
  const router = useRouter();
  const path = `/v1/endpoints/${id}`;
  const removed =
    active === undefined
      ? "All its connections end at once, and transactions in progress are rolled back."
      : `Its open connections (${active} now) end at once, and transactions in progress are rolled back.`;
  const change = (next: "open" | "closed") => (form: FormData) =>
    send("PUT", `${path}/state`, {
      state: next,
      epoch,
      drain_seconds: Number(form.get("drain") ?? 0),
      reason: form.get("reason"),
    });
  return (
    <>
      <Link href={`/gateway/${id}/settings`} className={buttonStyle}>
        Limits and pool
      </Link>
      {state === "open" ? (
        <ReasonDialog
          trigger="Close"
          title={`Close ${name}?`}
          confirm="Close endpoint"
          onConfirm={change("closed")}
        >
          <p className="text-secondary text-sm">
            {active === undefined ? "" : `${active} connections are open. `}
            New ones are turned away until you open it again.
            {settings.pool &&
              ` Applications that use the pool stay connected and wait, for at most ${settings.pool.wait} seconds each.`}
          </p>
          <Field
            label="Time to finish"
            hint="Whoever is still connected afterwards is cut off, and open transactions are rolled back. Applications without a pool often stay connected, so expect all of this time to pass."
          >
            <select name="drain" defaultValue="30" className={inputStyle}>
              <option value="0">None, end them at once</option>
              <option value="10">10 seconds</option>
              <option value="30">30 seconds</option>
              <option value="120">2 minutes</option>
              <option value="600">10 minutes</option>
            </select>
          </Field>
        </ReasonDialog>
      ) : (
        <ReasonDialog
          trigger="Open"
          title={`Open ${name}?`}
          confirm="Open endpoint"
          onConfirm={change("open")}
        />
      )}
      <ReasonDialog
        trigger="Remove"
        title={`Remove ${name}?`}
        confirm="Remove endpoint"
        onConfirm={async (form) => {
          const sent = await send("DELETE", path, {
            epoch,
            reason: form.get("reason"),
          });
          if (sent.ok) router.push("/gateway");
          return sent;
        }}
      >
        <p className="text-secondary text-sm">
          {removed} The gateway gives up the port. The database itself is not
          changed.
        </p>
      </ReasonDialog>
    </>
  );
}
