"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useState } from "react";
import { ReasonDialog } from "@/components/reason-dialog";
import { buttonStyle, ErrorMessage } from "@/components/ui";
import { send } from "@/lib/send";

export function ConnectionActions({ id, name }: { id: string; name: string }) {
  const router = useRouter();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const path = `/v1/connections/${id}`;
  return (
    <>
      <button
        type="button"
        disabled={busy}
        className={buttonStyle}
        onClick={async () => {
          setBusy(true);
          const sent = await send("POST", `${path}/discover`);
          setError(sent.ok ? "" : sent.message);
          setBusy(false);
          router.refresh();
        }}
      >
        {busy ? "Checking…" : "Check again"}
      </button>
      <Link href={`/connections/${id}/edit`} className={buttonStyle}>
        Edit
      </Link>
      <ReasonDialog
        trigger="Delete"
        title={`Delete ${name}?`}
        confirm="Delete connection"
        onConfirm={async (form) => {
          const sent = await send("DELETE", path, {
            reason: form.get("reason"),
          });
          if (sent.ok) router.push("/connections");
          return sent;
        }}
      >
        <p className="text-secondary text-sm">
          DBShift will forget this connection and its password. The database
          itself is not changed.
        </p>
      </ReasonDialog>
      <div className="basis-full">
        <ErrorMessage>{error}</ErrorMessage>
      </div>
    </>
  );
}
