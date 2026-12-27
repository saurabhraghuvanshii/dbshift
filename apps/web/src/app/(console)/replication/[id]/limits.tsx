"use client";

import { ReasonDialog } from "@/components/reason-dialog";
import { Field, Input } from "@/components/ui";
import { send } from "@/lib/send";
import type { ServerStatus } from "@/lib/types";

const mib = 1024 * 1024;

export function LimitsDialog({
  id,
  limits,
}: Pick<ServerStatus, "id" | "limits">) {
  return (
    <ReasonDialog
      trigger="Change limits"
      title="When does this server need attention?"
      confirm="Save limits"
      onConfirm={(form) =>
        send("PUT", `/v1/connections/${id}/limits`, {
          wal_bytes: Math.round(Number(form.get("wal")) * mib),
          lag_bytes: Math.round(Number(form.get("lag")) * mib),
          reason: form.get("reason"),
        })
      }
    >
      <Field
        label="WAL on disk (MiB)"
        hint="Warns at half of this. Choose less than the free disk space, which PostgreSQL does not report."
      >
        <Input
          name="wal"
          type="number"
          min={1}
          step="any"
          required
          defaultValue={limits.wal_bytes / mib}
        />
      </Field>
      <Field
        label="Lag of a reader (MiB)"
        hint="WAL that a standby or subscription has not applied yet"
      >
        <Input
          name="lag"
          type="number"
          min={1}
          step="any"
          required
          defaultValue={limits.lag_bytes / mib}
        />
      </Field>
    </ReasonDialog>
  );
}
