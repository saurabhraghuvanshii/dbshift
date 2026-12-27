import type { Metadata } from "next";
import Link from "next/link";
import { Suspense } from "react";
import { Alerts } from "@/components/alerts";
import { ReplicationState } from "@/components/replication";
import {
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  RowHeader,
  Section,
  Table,
} from "@/components/ui";
import { load } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import {
  databaseState,
  replicationState,
  total,
  worst,
} from "@/lib/replication";
import { serverSummary } from "@/lib/servers";
import type {
  AlertRecord,
  LogicalReplication,
  Plan,
  Replication,
  ServerStatus,
} from "@/lib/types";

export const metadata: Metadata = { title: "Replication" };

function sum(measured: Replication | LogicalReplication) {
  if ("databases" in measured) {
    const { databases } = measured;
    return {
      state: worst(databases.map(databaseState)),
      behind: total(databases.map((d) => d.source?.confirmed_behind)),
      kept: total(databases.map((d) => d.source?.slot?.retained_bytes)),
    };
  }
  return {
    state: replicationState(measured),
    behind: measured.source?.sender?.replay_behind,
    kept: measured.source?.slot?.retained_bytes,
  };
}

async function Measured({ id }: { id: string }) {
  const result = await load<Replication | LogicalReplication>(
    `/v1/migrations/${id}/replication`,
  );
  if (result.state !== "ok") {
    return (
      <>
        <Cell>Could not be measured</Cell>
        <Cell />
        <Cell />
      </>
    );
  }
  const { state, behind, kept } = sum(result.data);
  const size = (value: number | null | undefined) =>
    value === null || value === undefined ? "Not known" : formatBytes(value);
  return (
    <>
      <Cell>
        <ReplicationState state={state} />
      </Cell>
      <Cell>{size(behind)}</Cell>
      <Cell>{size(kept)}</Cell>
    </>
  );
}

function ServerRow({ server }: { server: ServerStatus }) {
  const seen = serverSummary(server);
  const size = (value: number | null) =>
    value === null ? "Not known" : formatBytes(value);
  return (
    <tr>
      <RowHeader>
        <Link href={`/replication/${server.id}`} className="underline">
          {server.name}
        </Link>
        {server.problem && (
          <span className="text-warn mt-1 block text-xs">
            ! {server.measured ? "Out of date" : "Not measured"}
          </span>
        )}
      </RowHeader>
      {seen ? (
        <>
          <Cell>
            {seen.slots === 0
              ? "None"
              : `${seen.slots}${seen.unused ? `, ${seen.unused} not in use` : ""}`}
          </Cell>
          <Cell>{seen.slots === 0 ? "None" : size(seen.kept)}</Cell>
          <Cell>{seen.readers === 0 ? "No readers" : size(seen.behind)}</Cell>
          <Cell>{seen.archive}</Cell>
        </>
      ) : (
        <>
          <Cell>{server.problem || "Not measured yet"}</Cell>
          <Cell />
          <Cell />
          <Cell />
        </>
      )}
    </tr>
  );
}

export default async function ReplicationPage() {
  const [result, servers, alerts] = await Promise.all([
    load<{ migrations: Plan[] }>("/v1/migrations"),
    load<{ servers: ServerStatus[] }>("/v1/servers"),
    load<{ alerts: AlertRecord[] }>("/v1/alerts"),
  ]);
  const live =
    result.state === "ok"
      ? result.data.migrations.filter((migration) => migration.replicating)
      : [];
  return (
    <>
      <PageHeader title="Replication" />
      <Section title="Alerts">
        {alerts.state === "ok" ? (
          <Alerts
            label="Alerts"
            alerts={alerts.data.alerts}
            none="No open alerts."
          />
        ) : (
          <NotLoaded state={alerts.state} />
        )}
      </Section>
      <h2 className="mt-8 text-sm font-medium">Live migrations</h2>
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
      <Section title="Servers">
        {servers.state !== "ok" ? (
          <NotLoaded state={servers.state} />
        ) : servers.data.servers.length === 0 ? (
          <Panel>
            No servers yet.{" "}
            <Link href="/connections" className="underline">
              Add a connection
            </Link>{" "}
            and DBShift starts to measure it.
          </Panel>
        ) : (
          <Table
            label="Servers"
            columns={["Server", "Slots", "WAL kept", "Lag", "Archiving"]}
          >
            {servers.data.servers.map((server) => (
              <ServerRow key={server.id} server={server} />
            ))}
          </Table>
        )}
      </Section>
    </>
  );
}
