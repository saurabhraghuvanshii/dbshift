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
import type { Endpoint } from "@/lib/types";

const modes = [
  {
    value: "transaction",
    title: "Transaction",
    hint: "Many applications share few server connections. Session features stop working: LISTEN, SET outside a transaction, advisory locks and temporary tables that outlast one.",
  },
  {
    value: "session",
    title: "Session",
    hint: "Works with almost every application, but each keeps a server connection until it disconnects.",
  },
];

export function SettingsForm({
  endpoint: { id, epoch, database, settings },
  ports,
  problem,
}: {
  endpoint: Endpoint;
  /** The current port of the pool, if any, and then the free ones. */
  ports: number[];
  /** Why the gateway cannot run pools, or "". */
  problem: string;
}) {
  const router = useRouter();
  const { pool } = settings;
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [pooled, setPooled] = useState(pool !== undefined);
  const [mode, setMode] = useState<string>(pool?.mode ?? "transaction");
  const page = `/gateway/${id}`;

  return (
    <form
      className="mt-6 max-w-xl space-y-4"
      onSubmit={async (event) => {
        event.preventDefault();
        const form = new FormData(event.currentTarget);
        const number = (name: string) => Number(form.get(name));
        setBusy(true);
        setError("");
        const sent = await send("PUT", `/v1/endpoints/${id}/settings`, {
          epoch,
          reason: form.get("reason"),
          max_connections: number("max_connections"),
          pool: pooled
            ? {
                port: number("port"),
                mode,
                size: number("size"),
                max_clients: number("max_clients"),
                wait_seconds: number("wait"),
                user: form.get("user"),
                password: form.get("password"),
              }
            : null,
        });
        if (sent.ok) {
          router.push(page);
          router.refresh();
        } else {
          setError(sent.message);
          setBusy(false);
        }
      }}
    >
      <Field
        label="Connection limit"
        hint="Connections through the gateway to this server, a pool's included. 0 means no limit. A lower limit does not end open ones."
      >
        <Input
          name="max_connections"
          type="number"
          min={0}
          max={5000}
          required
          defaultValue={settings.max_connections}
        />
      </Field>
      <label className="border-line bg-panel flex gap-3 rounded-md border p-3 text-sm">
        <input
          type="checkbox"
          checked={pooled}
          disabled={!pooled && (problem !== "" || ports.length === 0)}
          onChange={(event) => setPooled(event.target.checked)}
        />
        <span>
          Offer a pool
          <span className="text-secondary block text-xs">
            PgBouncer, on a port of its own. It decrypts what goes through it.
            Applications choose by port, and the endpoint&apos;s own port stays
            as it is.
          </span>
          {problem !== "" && (
            <span className="text-warn mt-1 block text-xs">! {problem}</span>
          )}
        </span>
      </label>
      {pool && !pooled && (
        <p className="text-warn text-sm">
          ! Applications connected to the pool are cut off.
        </p>
      )}
      {pooled && (
        <>
          <fieldset className="space-y-2 text-sm">
            <legend className="mb-1">Mode</legend>
            {modes.map(({ value, title, hint }) => (
              <label
                key={value}
                className="border-line bg-panel flex gap-3 rounded-md border p-3"
              >
                <input
                  type="radio"
                  name="mode"
                  value={value}
                  checked={mode === value}
                  onChange={() => setMode(value)}
                />
                <span>
                  {title}
                  <span className="text-secondary block text-xs">{hint}</span>
                </span>
              </label>
            ))}
          </fieldset>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Pool port" hint="Pooled applications connect here.">
              <select
                name="port"
                className={inputStyle}
                defaultValue={ports[0]}
              >
                {ports.map((port) => (
                  <option key={port}>{port}</option>
                ))}
              </select>
            </Field>
            <Field
              label="Server connections"
              hint="At most, for each database role."
            >
              <Input
                name="size"
                type="number"
                min={1}
                max={1000}
                required
                defaultValue={pool?.size ?? 20}
              />
            </Field>
            <Field
              label="Applications"
              hint="Connections to the pool, at most."
            >
              <Input
                name="max_clients"
                type="number"
                min={1}
                max={10000}
                required
                defaultValue={pool?.max_clients ?? 500}
              />
            </Field>
            <Field
              label="Longest wait in seconds"
              hint="Then an application gets an error, also while the endpoint is closed."
            >
              <Input
                name="wait"
                type="number"
                min={1}
                max={3600}
                required
                defaultValue={pool?.wait ?? 120}
              />
            </Field>
            <Field
              label="Role that looks up passwords"
              hint={`Made in ${database} by deploy/pgbouncer/setup.sql. See docs/pooling.md.`}
            >
              <Input
                name="user"
                required
                maxLength={63}
                autoComplete="off"
                defaultValue={pool?.user ?? "dbshift_pool"}
              />
            </Field>
            <Field
              label="Its password"
              hint={pool ? "Leave empty to keep it." : undefined}
            >
              <Input
                name="password"
                type="password"
                required={!pool}
                maxLength={200}
                autoComplete="new-password"
              />
            </Field>
          </div>
        </>
      )}
      <Field label="Reason" hint="Recorded in the audit log">
        <Input name="reason" required maxLength={500} autoComplete="off" />
      </Field>
      <ErrorMessage>{error}</ErrorMessage>
      <div className="flex gap-2">
        <button type="submit" disabled={busy} className={primaryButtonStyle}>
          {busy ? "Saving…" : "Save"}
        </button>
        <Link href={page} className={buttonStyle}>
          Cancel
        </Link>
      </div>
    </form>
  );
}
