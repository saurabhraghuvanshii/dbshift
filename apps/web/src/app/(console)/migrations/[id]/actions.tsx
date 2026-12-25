"use client";

import { useRouter } from "next/navigation";
import { useState } from "react";
import { ReasonDialog } from "@/components/reason-dialog";
import { ErrorMessage, primaryButtonStyle } from "@/components/ui";
import { send } from "@/lib/send";

export function MigrationActions({ id, name }: { id: string; name: string }) {
  const router = useRouter();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const path = `/v1/migrations/${id}`;
  return (
    <>
      <button
        type="button"
        disabled={busy}
        className={primaryButtonStyle}
        onClick={async () => {
          setBusy(true);
          setError("");
          const sent = await send("POST", `${path}/preflight`);
          setError(sent.ok ? "" : sent.message);
          setBusy(false);
          router.refresh();
        }}
      >
        {busy ? "Checking both servers…" : "Run checks"}
      </button>
      <ReasonDialog
        trigger="Delete"
        title={`Delete ${name}?`}
        confirm="Delete plan"
        onConfirm={async (form) => {
          const sent = await send("DELETE", path, {
            reason: form.get("reason"),
          });
          if (sent.ok) router.push("/migrations");
          return sent;
        }}
      >
        <p className="text-secondary text-sm">
          This deletes the plan and its reports. No database is changed.
        </p>
      </ReasonDialog>
      <div className="basis-full">
        <ErrorMessage>{error}</ErrorMessage>
      </div>
    </>
  );
}
