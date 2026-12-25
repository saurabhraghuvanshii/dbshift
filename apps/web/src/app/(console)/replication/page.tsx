import type { Metadata } from "next";
import Link from "next/link";
import { Suspense } from "react";
import { ReplicationState } from "@/components/replication";
import {
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  RowHeader,
  Table,
} from "@/components/ui";
import { load } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import type { Plan, Replication } from "@/lib/types";

export const metadata: Metadata = { title: "Replication" };

async function Measured({ id }: { id: string }) {
  const result = await load<Replication>(`/v1/migrations/${id}/replication`);
  if (result.state !== "ok") {
    return (
      <>
        <Cell>Could not be measured</Cell>
        <Cell />
        <Cell />
      </>
    );
  }
  const { source } = result.data;
  const size = (value: number | null | undefined) =>
    value === null || value === undefined ? "Not known" : formatBytes(value);
  return (
    <>
      <Cell>
        <ReplicationState measured={result.data} />
      </Cell>
      <Cell>{size(source?.sender?.replay_behind)}</Cell>
      <Cell>{size(source?.slot?.retained_bytes)}</Cell>
    </>
  );
}

export default async function ReplicationPage() {
  const result = await load<{ migrations: Plan[] }>("/v1/migrations");
  const live =
    result.state === "ok"
      ? result.data.migrations.filter((migration) => migration.replicating)
      : [];
  return (
    <>
      <PageHeader title="Replication" />
      <p className="text-secondary mt-1 text-sm">
        Live migrations, as both servers report them now.
      </p>
      {result.state !== "ok" ? (
        <NotLoaded state={result.state} />
      ) : live.length === 0 ? (
        <Panel>No live migration is in progress.</Panel>
      ) : (
        <Table
          label="Replication"
          columns={[
            "Migration",
            "From",
            "To",
            "State",
            "Behind",
            "WAL kept on source",
          ]}
        >
          {live.map((migration) => (
            <tr key={migration.id}>
              <RowHeader>
                <Link
                  href={`/migrations/${migration.id}`}
                  className="underline"
                >
                  {migration.name}
                </Link>
              </RowHeader>
              <Cell>{migration.source_name}</Cell>
              <Cell>{migration.target_name}</Cell>
              <Suspense fallback={<Cell>Measuring…</Cell>}>
                <Measured id={migration.id} />
              </Suspense>
            </tr>
          ))}
        </Table>
      )}
    </>
  );
}
