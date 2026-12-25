import type { Metadata } from "next";
import Link from "next/link";
import {
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  primaryButtonStyle,
  RowHeader,
  Section,
  Table,
} from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import type { Adapter, Connection } from "@/lib/types";

export const metadata: Metadata = { title: "Connections" };

export default async function ConnectionsPage() {
  const [user, connections, adapters] = await Promise.all([
    currentUser(),
    load<{ connections: Connection[] }>("/v1/connections"),
    load<{ adapters: Adapter[] }>("/v1/adapters"),
  ]);
  const canWrite =
    user.state === "ok" && user.data.permissions.includes("connections:write");
  return (
    <>
      <PageHeader title="Connections">
        {canWrite && (
          <Link href="/connections/new" className={primaryButtonStyle}>
            Add connection
          </Link>
        )}
      </PageHeader>
      {connections.state !== "ok" ? (
        <NotLoaded state={connections.state} />
      ) : connections.data.connections.length === 0 ? (
        <Panel>No connections yet.</Panel>
      ) : (
        <Table
          label="Connections"
          columns={["Name", "Purpose", "Address", "Version", "TLS", "Findings"]}
        >
          {connections.data.connections.map((connection) => (
            <tr key={connection.id}>
              <RowHeader>
                <Link
                  href={`/connections/${connection.id}`}
                  className="underline"
                >
                  {connection.name}
                </Link>
              </RowHeader>
              <Cell>{connection.purpose}</Cell>
              <Cell>
                <code>
                  {connection.host}:{connection.port}
                </code>
              </Cell>
              <Cell>{connection.discovery.version}</Cell>
              <Cell>{connection.discovery.tls ? "Verified" : "Off"}</Cell>
              <Cell>{connection.discovery.findings.length}</Cell>
            </tr>
          ))}
        </Table>
      )}
      {adapters.state === "ok" && (
        <Section title="What each adapter supports">
          <Table
            label="Adapter support"
            columns={[
              "Operation",
              ...adapters.data.adapters.map(({ title }) => title),
            ]}
          >
            {adapters.data.adapters[0]?.capabilities.map(({ operation }) => (
              <tr key={operation}>
                <RowHeader>{operation.replaceAll("_", " ")}</RowHeader>
                {adapters.data.adapters.map((adapter) => {
                  const capability = adapter.capabilities.find(
                    (candidate) => candidate.operation === operation,
                  );
                  return (
                    <Cell key={adapter.name}>
                      {capability?.support === "available"
                        ? "✓ Available"
                        : capability
                          ? `Planned for phase ${capability.phase}`
                          : "Not supported"}
                    </Cell>
                  );
                })}
              </tr>
            ))}
          </Table>
        </Section>
      )}
    </>
  );
}
