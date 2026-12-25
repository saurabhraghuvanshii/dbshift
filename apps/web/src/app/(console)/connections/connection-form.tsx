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
import type { Connection } from "@/lib/types";

export function ConnectionForm({ connection }: { connection?: Connection }) {
  const router = useRouter();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [purpose, setPurpose] = useState(connection?.purpose ?? "source");
  const [tls, setTls] = useState(connection?.tls_mode ?? "verify-full");

  return (
    <form
      className="mt-6 max-w-xl space-y-4"
      onSubmit={async (event) => {
        event.preventDefault();
        const form = new FormData(event.currentTarget);
        setBusy(true);
        setError("");
        const sent = await send<Connection>(
          connection ? "PUT" : "POST",
          connection ? `/v1/connections/${connection.id}` : "/v1/connections",
          {
            ...Object.fromEntries(form),
            port: Number(form.get("port")),
            ca_cert: form.get("ca_cert") ?? "",
          },
        );
        if (sent.ok) {
          router.push(`/connections/${sent.data.id}`);
          router.refresh();
        } else {
          setError(sent.message);
          setBusy(false);
        }
      }}
    >
      <Field label="Name">
        <Input
          name="name"
          required
          maxLength={100}
          defaultValue={connection?.name}
        />
      </Field>
      <Field label="Purpose">
        <select
          name="purpose"
          className={inputStyle}
          value={purpose}
          onChange={(event) =>
            setPurpose(event.target.value as Connection["purpose"])
          }
        >
          <option value="source">Source: migrate from here</option>
          <option value="target">Target: migrate to here</option>
        </select>
      </Field>
      <div className="grid gap-4 sm:grid-cols-[1fr_8rem]">
        <Field
          label="Host"
          hint="Must be on this install's list of allowed destinations"
        >
          <Input
            name="host"
            required
            autoCapitalize="none"
            spellCheck={false}
            defaultValue={connection?.host}
          />
        </Field>
        <Field label="Port">
          <Input
            name="port"
            type="number"
            required
            min={1}
            max={65535}
            defaultValue={connection?.port ?? 5432}
          />
        </Field>
      </div>
      {purpose === "source" ? (
        <Field
          key="replication"
          label="Replication address (optional)"
          hint="Only if the target reaches this server elsewhere than DBShift does, for example db.internal:5432"
        >
          <Input
            name="replication_address"
            autoCapitalize="none"
            spellCheck={false}
            defaultValue={connection?.replication_address}
          />
        </Field>
      ) : (
        <Field
          key="agent"
          label="Agent address (optional)"
          hint="Where dbshift-agent listens, for example 10.0.0.5:7443. Dry runs do not need it"
        >
          <Input
            name="agent_address"
            autoCapitalize="none"
            spellCheck={false}
            defaultValue={connection?.agent_address}
          />
        </Field>
      )}
      <Field label="Database">
        <Input
          name="database"
          required
          spellCheck={false}
          defaultValue={connection?.database ?? "postgres"}
        />
      </Field>
      <Field label="Username">
        <Input
          name="username"
          required
          autoComplete="off"
          spellCheck={false}
          defaultValue={connection?.username}
        />
      </Field>
      <Field
        label="Password"
        hint={
          connection
            ? "Enter it again: saved passwords are never sent to changed settings"
            : "Stored encrypted and never shown again"
        }
      >
        <Input
          name="password"
          type="password"
          required
          autoComplete="new-password"
        />
      </Field>
      <Field label="TLS">
        <select
          name="tls_mode"
          className={inputStyle}
          value={tls}
          onChange={(event) =>
            setTls(event.target.value as Connection["tls_mode"])
          }
        >
          <option value="verify-full">Required, certificate verified</option>
          <option value="disable">
            Off, for databases on this machine only
          </option>
        </select>
      </Field>
      {tls === "verify-full" && (
        <Field
          label="CA certificate (optional)"
          hint="PEM. Leave empty for a publicly trusted certificate"
        >
          <textarea
            name="ca_cert"
            rows={5}
            spellCheck={false}
            className={`${inputStyle} font-mono`}
            defaultValue={connection?.ca_cert}
          />
        </Field>
      )}
      <ErrorMessage>{error}</ErrorMessage>
      <div className="flex gap-2">
        <button type="submit" disabled={busy} className={primaryButtonStyle}>
          {busy ? "Testing the connection…" : "Test and save"}
        </button>
        <Link
          href={connection ? `/connections/${connection.id}` : "/connections"}
          className={buttonStyle}
        >
          Cancel
        </Link>
      </div>
    </form>
  );
}
