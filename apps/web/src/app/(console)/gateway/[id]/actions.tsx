"use client";

import { useRouter } from "next/navigation";
import { ReasonDialog } from "@/components/reason-dialog";
import { send } from "@/lib/send";
import type { Endpoint } from "@/lib/types";

export function EndpointActions({
  endpoint: { id, name, epoch, state },
  active,
}: {
  endpoint: Endpoint;
  /** Connections open now, if the gateway says. */
  active: number | undefined;
}) {
  const router = useRouter();
  const path = `/v1/endpoints/${id}`;
  const interrupted =
    active === undefined
      ? "All its connections end at once, and transactions in progress are rolled back."
      : `Its open connections (${active} now) end at once, and transactions in progress are rolled back.`;
  const change = (next: "open" | "closed") => (form: FormData) =>
    send("PUT", `${path}/state`, {
      state: next,
      epoch,
      reason: form.get("reason"),
    });
  return (
    <>
      {state === "open" ? (
        <ReasonDialog
          trigger="Close"
          title={`Close ${name}?`}
          confirm="Close endpoint"
          onConfirm={change("closed")}
        >
          <p className="text-secondary text-sm">
            {interrupted} New ones are turned away until you open it again.
            Applications that connect to the server directly are not affected.
          </p>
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
          {interrupted} The gateway gives up the port. The database itself is
          not changed.
        </p>
      </ReasonDialog>
    </>
  );
}
