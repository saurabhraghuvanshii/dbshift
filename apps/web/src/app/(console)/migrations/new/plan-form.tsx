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
import type { Connection, Migration } from "@/lib/types";

export function PlanForm({
  sources,
  targets,
}: {
  sources: Connection[];
  targets: Connection[];
}) {
  const router = useRouter();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [strategy, setStrategy] = useState("physical");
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
        const sent = await send<Migration>("POST", "/v1/migrations", {
          name: form.get("name"),
          strategy,
          source_id: sourceId,
          target_id: form.get("target_id"),
          databases: form.getAll("databases"),
        });
        if (sent.ok) {
          router.push(`/migrations/${sent.data.id}`);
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
        <Field label="Target">
          <select name="target_id" className={inputStyle}>
            {targets.map(({ id, name }) => (
              <option key={id} value={id}>
                {name}
              </option>
            ))}
          </select>
        </Field>
      </div>
      <fieldset className="space-y-2 text-sm">
        <legend className="mb-1">Strategy</legend>
        {[
          {
            value: "physical",
            title: "Physical",
            hint: "Copies the whole server exactly. Needs the same major version and platform, and an empty target.",
          },
          {
            value: "logical",
            title: "Logical",
            hint: "Copies chosen databases row by row. Works across versions, with more restrictions on tables. The databases must not exist on the target yet.",
          },
        ].map(({ value, title, hint }) => (
          <label
            key={value}
            className="border-line bg-panel flex gap-3 rounded-md border p-3"
          >
            <input
              type="radio"
              name="strategy"
              value={value}
              checked={strategy === value}
              onChange={() => setStrategy(value)}
            />
            <span>
              {title}
              <span className="text-secondary block text-xs">{hint}</span>
            </span>
          </label>
        ))}
      </fieldset>
      {strategy === "logical" && (
        <fieldset className="space-y-2 text-sm">
          <legend className="mb-1">Databases to move</legend>
          {source?.discovery.databases.map(({ name }) => (
            <label key={`${sourceId}:${name}`} className="flex gap-3">
              <input type="checkbox" name="databases" value={name} />
              {name}
            </label>
          ))}
          <p className="text-secondary text-xs">
            Missing one? Open the source connection and choose “Check again”.
          </p>
        </fieldset>
      )}
      <ErrorMessage>{error}</ErrorMessage>
      <div className="flex gap-2">
        <button type="submit" disabled={busy} className={primaryButtonStyle}>
          Create plan
        </button>
        <Link href="/migrations" className={buttonStyle}>
          Cancel
        </Link>
      </div>
    </form>
  );
}
