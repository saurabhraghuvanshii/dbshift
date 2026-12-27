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
import type { Connection, Endpoint } from "@/lib/types";

export function EndpointForm({
  sources,
  ports,
}: {
  sources: Connection[];
  ports: number[];
}) {
  const router = useRouter();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [sourceId, setSourceId] = useState(sources[0]?.id ?? "");
  const source = sources.find(({ id }) => id === sourceId);

  return (
    <form
      className="mt-6 max-w-xl space-y-4"
      onSubmit={async (event) => {
        event.preventDefault();
        const form = new FormData(event.currentTarget);
        setBusy(true);
        setError("");
        const sent = await send<Endpoint>("POST", "/v1/endpoints", {
          name: form.get("name"),
          // A primary can only have a writer, and a standby only a reader.
          role: source?.discovery.in_recovery ? "reader" : "writer",
          port: Number(form.get("port")),
          connection_id: sourceId,
          database: form.get("database"),
          reason: form.get("reason"),
        });
        if (sent.ok) {
          router.push(`/gateway/${sent.data.id}`);
          router.refresh();
        } else {
          setError(sent.message);
          setBusy(false);
        }
      }}
    >
      <Field label="Name">
        <Input name="name" required maxLength={100} autoComplete="off" />
      </Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Source">
          <select
            className={inputStyle}
            value={sourceId}
            onChange={(event) => setSourceId(event.target.value)}
          >
            {sources.map(({ id, name }) => (
              <option key={id} value={id}>
                {name}
              </option>
            ))}
          </select>
        </Field>
        <Field
          label="Database"
          hint="For your records. The gateway cannot see which database an application opens."
        >
          <select key={sourceId} name="database" className={inputStyle}>
            {source?.discovery.databases.map(({ name }) => (
              <option key={name}>{name}</option>
            ))}
          </select>
        </Field>
      </div>
      <p className="text-secondary text-sm">
        {source?.discovery.in_recovery
          ? "This server is a standby, so this will be a reader. It can be behind: an application may not see what it has just written. It must choose this port itself, and nothing sends it here."
          : "This server is a primary, so this will be a writer. It always shows what was written last."}
      </p>
      <Field label="Port" hint="Applications connect to this port.">
        <select name="port" className={inputStyle}>
          {ports.map((port) => (
            <option key={port}>{port}</option>
          ))}
        </select>
      </Field>
      <Field label="Reason" hint="Recorded in the audit log">
        <Input name="reason" required maxLength={500} autoComplete="off" />
      </Field>
      <ErrorMessage>{error}</ErrorMessage>
      <div className="flex gap-2">
        <button type="submit" disabled={busy} className={primaryButtonStyle}>
          Add endpoint
        </button>
        <Link href="/gateway" className={buttonStyle}>
          Cancel
        </Link>
      </div>
    </form>
  );
}
