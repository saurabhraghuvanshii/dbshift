import type { Metadata } from "next";
import Link from "next/link";
import { DependencyGraph } from "@/components/dependency-graph";
import {
  buttonStyle,
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  RowHeader,
  Section,
  Table,
} from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import {
  consumerAddress,
  consumerPath,
  coverageLimits,
  seenLabels,
} from "@/lib/dependencies";
import { formatTime } from "@/lib/format";
import type { ServerUse } from "@/lib/types";
import { Withdraw } from "./withdraw";

export const metadata: Metadata = { title: "Dependencies" };

type Props = { params: Promise<{ id: string }> };

export default async function ServerDependenciesPage({ params }: Props) {
  const { id } = await params;
  const [user, result] = await Promise.all([
    currentUser(),
    load<{ servers: ServerUse[] }>(
      `/v1/dependencies?connection_id=${encodeURIComponent(id)}`,
    ),
  ]);
  const use = result.state === "ok" ? result.data.servers[0] : undefined;
  if (!use) {
    return (
      <>
        <PageHeader title="Dependencies" />
        <NotLoaded
          state={result.state === "forbidden" ? "forbidden" : "unavailable"}
        />
      </>
    );
  }
  const { coverage, consumers, dependencies } = use;
  const mayWrite =
    user.state === "ok" && user.data.permissions.includes("connections:write");
  const names = new Map(dependencies.map(({ id, name }) => [id, name]));
  const limits = coverage
    ? coverageLimits(coverage, use.problem, new Date())
    : [];
  return (
    <>
      <PageHeader title={`Who uses ${use.name}`}>
        {mayWrite && (
          <Link href={`/dependencies/${id}/new`} className={buttonStyle}>
            Declare an application
          </Link>
        )}
      </PageHeader>
      <Panel>
        {coverage ? (
          <>
            <p>
              DBShift looks about every 15 seconds who is connected, since{" "}
              {formatTime(coverage.since)}.
            </p>
            <ul
              aria-label="Limits"
              className="text-secondary mt-2 list-disc space-y-1 pl-5"
            >
              {limits.map((limit) => (
                <li key={limit}>{limit}</li>
              ))}
              <li>
                Whoever did not connect in this time is missing, such as a
                yearly job. Declare those you know.
              </li>
            </ul>
          </>
        ) : (
          <p>
            {use.problem ||
              "DBShift has not looked at this server yet. This takes some seconds."}
          </p>
        )}
      </Panel>
      {(consumers.length > 0 || dependencies.length > 0) && (
        <Section title="Graph">
          <DependencyGraph use={use} />
        </Section>
      )}
      {coverage && (
        <Section title={`Seen (${consumers.length})`}>
          {consumers.length === 0 ? (
            <Panel>Nobody has connected since DBShift began to look.</Panel>
          ) : (
            <Table
              label="Seen"
              columns={[
                "Application name",
                "Role",
                "Database",
                "From",
                "Through",
                "State",
                "Last seen",
                "Declared as",
              ]}
            >
              {consumers.map((consumer) => (
                <tr key={consumer.id}>
                  <RowHeader>
                    {consumer.application || (
                      <span className="text-secondary">None</span>
                    )}
                    {consumer.replication && (
                      <span className="text-secondary"> (replication)</span>
                    )}
                  </RowHeader>
                  <Cell>{consumer.role || "Not visible"}</Cell>
                  <Cell>
                    {consumer.database || (consumer.role ? "–" : "Not visible")}
                  </Cell>
                  <Cell>
                    <span className="font-mono text-xs">
                      {consumerAddress(consumer)}
                    </span>
                  </Cell>
                  <Cell>
                    {consumer.endpoint_id ? (
                      <Link
                        href={`/gateway/${consumer.endpoint_id}`}
                        className="underline"
                      >
                        {consumerPath(consumer)}
                      </Link>
                    ) : (
                      consumerPath(consumer)
                    )}
                  </Cell>
                  <Cell>
                    {seenLabels[consumer.state]}
                    {consumer.state === "connected" &&
                      `, ${consumer.connections}`}
                  </Cell>
                  <Cell>{formatTime(consumer.last_seen)}</Cell>
                  <Cell>
                    {consumer.declared
                      .map((one) => names.get(one))
                      .join(", ") || (
                      <span className="text-warn">Undeclared</span>
                    )}
                  </Cell>
                </tr>
              ))}
            </Table>
          )}
          <p className="text-secondary mt-2 text-xs">
            Direct means not through this gateway. Unclear means that DBShift
            cannot tell: something between it and the server changes addresses,
            or it may not see them.
          </p>
        </Section>
      )}
      <Section title={`Declared (${dependencies.length})`}>
        {dependencies.length === 0 ? (
          <Panel>
            Nothing declared. Declaring an application says who owns it, and
            shows when it is no longer seen.
          </Panel>
        ) : (
          <Table
            label="Declared"
            columns={["Name", "Owner", "Recognized by", "State", "Note", ""]}
          >
            {dependencies.map((one) => (
              <tr key={one.id}>
                <RowHeader>{one.name}</RowHeader>
                <Cell>{one.owner || "–"}</Cell>
                <Cell>
                  {[
                    one.role && `role ${one.role}`,
                    one.application && `application ${one.application}`,
                    one.address && `address ${one.address}`,
                    one.database && `database ${one.database}`,
                  ]
                    .filter(Boolean)
                    .join(", ")}
                </Cell>
                <Cell>
                  <span
                    className={
                      ["stale", "never"].includes(one.state)
                        ? "text-warn"
                        : undefined
                    }
                  >
                    {seenLabels[one.state]}
                  </span>
                  {one.last_seen && ` ${formatTime(one.last_seen)}`}
                </Cell>
                <Cell>{one.note}</Cell>
                <Cell>
                  {mayWrite && <Withdraw id={one.id} name={one.name} />}
                </Cell>
              </tr>
            ))}
          </Table>
        )}
      </Section>
    </>
  );
}
