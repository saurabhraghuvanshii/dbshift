"use client";

import { useRouter } from "next/navigation";
import { useState } from "react";
import { ReasonDialog } from "@/components/reason-dialog";
import {
  buttonStyle,
  ErrorMessage,
  Field,
  Input,
  inputStyle,
  primaryButtonStyle,
} from "@/components/ui";
import { send } from "@/lib/send";
import { type Role, roles } from "@/lib/types";

export function ChangeRole({
  id,
  label,
  role,
}: {
  id: string;
  label: string;
  role: Role | "";
}) {
  return (
    <ReasonDialog
      trigger="Change role"
      title={`Change role for ${label}`}
      confirm="Save role"
      onConfirm={(form) =>
        send("PUT", `/v1/users/${id}/role`, {
          role: form.get("role"),
          reason: form.get("reason"),
        })
      }
    >
      <Field label="Role">
        <select name="role" className={inputStyle} defaultValue={role}>
          <option value="">No access</option>
          {roles.map(({ value, title, can }) => (
            <option key={value} value={value}>
              {title}: {can.toLowerCase()}
            </option>
          ))}
        </select>
      </Field>
    </ReasonDialog>
  );
}

export function RevokeToken({ id, name }: { id: string; name: string }) {
  const router = useRouter();
  const [confirming, setConfirming] = useState(false);
  const [error, setError] = useState("");
  return (
    <>
      <button
        type="button"
        className={buttonStyle}
        aria-label={`${confirming ? "Confirm revoking" : "Revoke"} ${name}`}
        onBlur={() => setConfirming(false)}
        onClick={async () => {
          if (!confirming) {
            setConfirming(true);
            return;
          }
          const sent = await send("DELETE", `/v1/tokens/${id}`);
          setError(sent.ok ? "" : sent.message);
          router.refresh();
        }}
      >
        {confirming ? "Revoke now?" : "Revoke"}
      </button>
      <ErrorMessage>{error}</ErrorMessage>
    </>
  );
}

export function CreateToken() {
  const router = useRouter();
  const [error, setError] = useState("");
  const [token, setToken] = useState("");
  return (
    <form
      className="border-line bg-panel mt-3 space-y-4 rounded-lg border p-4"
      onSubmit={async (event) => {
        event.preventDefault();
        const element = event.currentTarget;
        const form = new FormData(element);
        const sent = await send<{ token: string }>("POST", "/v1/tokens", {
          name: form.get("name"),
          role: form.get("role"),
          days: Number(form.get("days")),
        });
        setError(sent.ok ? "" : sent.message);
        setToken(sent.ok ? sent.data.token : "");
        if (sent.ok) {
          element.reset();
          router.refresh();
        }
      }}
    >
      <div className="grid gap-4 sm:grid-cols-3">
        <Field label="Token name">
          <Input name="name" required maxLength={100} autoComplete="off" />
        </Field>
        <Field label="Role">
          <select name="role" className={inputStyle}>
            <option value="viewer">Viewer</option>
            <option value="operator">Operator</option>
          </select>
        </Field>
        <Field label="Days until it expires">
          <Input
            name="days"
            type="number"
            required
            min={1}
            max={90}
            defaultValue={30}
          />
        </Field>
      </div>
      <ErrorMessage>{error}</ErrorMessage>
      <button type="submit" className={primaryButtonStyle}>
        Create token
      </button>
      <div role="status" className="text-sm">
        {token && (
          <>
            <p>Copy this token now. It will not be shown again.</p>
            <code className="bg-background mt-2 block rounded-md p-3 break-all select-all">
              {token}
            </code>
          </>
        )}
      </div>
    </form>
  );
}
