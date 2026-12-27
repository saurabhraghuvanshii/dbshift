"use client";

import { ReasonDialog } from "@/components/reason-dialog";
import { send } from "@/lib/send";

export function Withdraw({ id, name }: { id: string; name: string }) {
  return (
    <ReasonDialog
      trigger="Remove"
      title={`Remove ${name}?`}
      confirm="Remove application"
      onConfirm={(form) =>
        send("DELETE", `/v1/dependencies/${id}`, { reason: form.get("reason") })
      }
    >
      <p className="text-secondary text-sm">
        Only the entry is removed. What DBShift saw stays, and shows as
        undeclared.
      </p>
    </ReasonDialog>
  );
}
