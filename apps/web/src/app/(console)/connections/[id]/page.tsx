import type { Metadata } from "next";
import Link from "next/link";
import {
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  RowHeader,
  Section,
  Table,
} from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import { formatBytes, formatTime } from "@/lib/format";
import type { Connection } from "@/lib/types";
import { ConnectionActions } from "./actions";

export const metadata: Metadata = { title: "Connection" };

export default async function ConnectionPage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  const [user, result] = await Promise.all([
    currentUser(),
    load<Connection>(`/v1/connections/${encodeURIComponent(id)}`),
  ]);
  if (result.state !== "ok") {
    return (
      <>
        <PageHeader title="Connection" />
        <NotLoaded state={result.state} />
      </>
    );
  }
  const connection = result.data;
  const found = connection.discovery;
  const facts: [string, string | number][] = [
    ["Purpose", connection.purpose],
    ["Address", `${connection.host}:${connection.port}`],
    connection.purpose === "source"
      ? ["Replication address", connection.replication_address || "Same"]
      : ["Agent address", connection.agent_address || "None"],
    ["Database", connection.database],
    ["Username", connection.username],
    ["PostgreSQL version", found.version],
    ["TLS", found.tls ? "On, certificate verified" : "Off"],
    ["Server role", found.in_recovery ? "Standby" : "Primary"],
    ["System identifier", found.system_identifier],
    ["wal_level", found.wal_level],
    ["max_wal_senders", found.max_wal_senders],
    ["max_replication_slots", found.max_replication_slots],
    [
      "Can start replication",
      found.role_replication || found.role_superuser ? "Yes" : "No",
    ],
  ];
  return (
    <>
      <PageHeader title={connection.name}>
        {user.state === "ok" &&
          user.data.permissions.includes("connections:write") && (
            <ConnectionActions id={connection.id} name={connection.name} />
          )}
      </PageHeader>
      <p className="text-secondary mt-1 text-xs">
        Last checked {formatTime(connection.discovered_at)}. These facts may
        have changed since.{" "}
        <Link href={`/replication/${connection.id}`} className="underline">
          See WAL, slots and lag
        </Link>
      </p>

      <Section title="Findings">
        {found.findings.length === 0 ? (
          <Panel>
            Nothing to report. This is not a full compatibility check.
          </Panel>
        ) : (
          <Panel>
            <ul className="space-y-2">
              {found.findings.map(({ code, message }) => (
                <li key={code} className="flex gap-3">
                  <span aria-hidden="true" className="text-warn font-mono">
                    !
                  </span>
                  {message}
                </li>
              ))}
            </ul>
          </Panel>
        )}
      </Section>

      <Section title="Server">
        <Panel>
          <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[12rem_1fr]">
            {facts.map(([name, value]) => (
              <div key={name} className="sm:contents">
                <dt className="text-secondary">{name}</dt>
                <dd className="font-mono break-all">{value}</dd>
              </div>
            ))}
          </dl>
        </Panel>
      </Section>

      <Section title="Databases">
        <Table label="Databases" columns={["Name", "Size"]}>
          {found.databases.map((database) => (
            <tr key={database.name}>
              <RowHeader>{database.name}</RowHeader>
              <Cell>
                {database.size_bytes === null
                  ? "Not visible to this role"
                  : formatBytes(database.size_bytes)}
              </Cell>
            </tr>
          ))}
        </Table>
        {found.databases_truncated && (
          <p className="text-secondary mt-2 text-xs">
            Only the first {found.databases.length} databases are shown.
          </p>
        )}
      </Section>
    </>
  );
}
