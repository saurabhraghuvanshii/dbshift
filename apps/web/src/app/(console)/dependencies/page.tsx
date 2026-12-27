import type { Metadata } from "next";
import Link from "next/link";
import {
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  RowHeader,
  Table,
} from "@/components/ui";
import { load } from "@/lib/api";
import { formatTime } from "@/lib/format";
import type { ServerUse } from "@/lib/types";

export const metadata: Metadata = { title: "Dependencies" };

export default async function DependenciesPage() {
  const result = await load<{ servers: ServerUse[] }>("/v1/dependencies");
  return (
    <>
      <PageHeader title="Dependencies" />
      <p className="text-secondary mt-1 text-sm">
        Which applications use each server, and whether they would follow the
        gateway to another one.
      </p>
      {result.state !== "ok" ? (
        <NotLoaded state={result.state} />
      ) : result.data.servers.length === 0 ? (
        <Panel>
          No servers yet.{" "}
          <Link href="/connections/new" className="underline">
            Add a connection
          </Link>{" "}
          first.
        </Panel>
      ) : (
        <Table
          label="Servers"
          columns={[
            "Server",
            "Kinds of clients",
            "Direct",
            "Unclear",
            "Undeclared",
            "Declared, not seen",
            "Watched since",
          ]}
        >
          {result.data.servers.map((use) => {
            const count = (keep: (c: (typeof use.consumers)[0]) => boolean) =>
              use.coverage ? use.consumers.filter(keep).length : "–";
            return (
              <tr key={use.connection_id}>
                <RowHeader>
                  <Link
                    href={`/dependencies/${use.connection_id}`}
                    className="underline"
                  >
                    {use.name}
                  </Link>
                  <span className="text-secondary"> {use.purpose}</span>
                </RowHeader>
                <Cell>{count(() => true)}</Cell>
                <Cell>{count(({ via }) => via === "direct")}</Cell>
                <Cell>{count(({ via }) => via === "unclear")}</Cell>
                <Cell>{count(({ declared }) => declared.length === 0)}</Cell>
                <Cell>
                  {
                    use.dependencies.filter(({ state }) =>
                      ["stale", "never"].includes(state),
                    ).length
                  }
                </Cell>
                <Cell>
                  {use.coverage
                    ? formatTime(use.coverage.since)
                    : use.problem || "Not yet"}
                </Cell>
              </tr>
            );
          })}
        </Table>
      )}
    </>
  );
}
