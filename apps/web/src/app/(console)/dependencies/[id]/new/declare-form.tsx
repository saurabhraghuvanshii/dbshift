"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useState } from "react";
import {
  buttonStyle,
  ErrorMessage,
  Field,
  Input,
  inputStyle,
  primaryButtonStyle,
} from "@/components/ui";
import { send } from "@/lib/send";

export function DeclareForm({
  connectionId,
  databases,
}: {
  connectionId: string;
  databases: string[];
}) {
  const router = useRouter();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const back = `/dependencies/${connectionId}`;
  return (
    <form
      className="mt-6 max-w-xl space-y-4"
      onSubmit={async (event) => {
        event.preventDefault();
        const form = new FormData(event.currentTarget);
        setBusy(true);
        setError("");
        const sent = await send("POST", "/v1/dependencies", {
          connection_id: connectionId,
          ...Object.fromEntries(form),
        });
        if (sent.ok) {
          router.push(back);
          router.refresh();
        } else {
          setError(sent.message);
          setBusy(false);
        }
      }}
    >
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Name">
          <Input name="name" required maxLength={100} autoComplete="off" />
        </Field>
        <Field label="Owner" hint="Whom to ask before a migration.">
          <Input name="owner" maxLength={200} autoComplete="off" />
        </Field>
      </div>
      <fieldset className="border-line space-y-4 rounded-lg border p-4">
        <legend className="px-1 text-sm">How to recognize it</legend>
        <p className="text-secondary text-sm">
          Fill in at least a role, an application name or an address. A client
          counts as this application if everything you fill in fits.
        </p>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Role">
            <Input name="role" maxLength={63} autoComplete="off" />
          </Field>
          <Field label="Application name">
            <Input name="application" maxLength={63} autoComplete="off" />
          </Field>
          <Field label="Address" hint="Such as 10.0.0.5 or 10.0.0.0/24.">
            <Input name="address" maxLength={50} autoComplete="off" />
          </Field>
          <Field label="Database">
            <select name="database" className={inputStyle}>
              <option value="">Any</option>
              {databases.map((name) => (
                <option key={name}>{name}</option>
              ))}
            </select>
          </Field>
        </div>
      </fieldset>
      <Field label="Note">
        <Input name="note" maxLength={500} autoComplete="off" />
      </Field>
      <Field label="Reason" hint="Recorded in the audit log">
        <Input name="reason" required maxLength={500} autoComplete="off" />
      </Field>
      <ErrorMessage>{error}</ErrorMessage>
      <div className="flex gap-2">
        <button type="submit" disabled={busy} className={primaryButtonStyle}>
          Declare
        </button>
        <Link href={back} className={buttonStyle}>
          Cancel
        </Link>
      </div>
    </form>
  );
}
