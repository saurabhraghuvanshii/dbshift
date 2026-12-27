import type { Metadata } from "next";
import Link from "next/link";
import { EndpointState } from "@/components/endpoint-state";
import {
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  primaryButtonStyle,
  RowHeader,
  Table,
} from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import { formatTime } from "@/lib/format";
import { gatewayHost, liveStatus, strays } from "@/lib/gateway";
import type { Endpoint, GatewayView } from "@/lib/types";

export const metadata: Metadata = { title: "Gateway" };

export default async function GatewayPage() {
  const [user, result] = await Promise.all([
    currentUser(),
    load<{ endpoints: Endpoint[]; gateway: GatewayView }>("/v1/endpoints"),
  ]);
  if (result.state !== "ok") {
    return (
      <>
        <PageHeader title="Gateway" />
        <NotLoaded state={result.state} />
      </>
    );
  }
  const { endpoints, gateway } = result.data;
  const unknown = strays(endpoints, gateway);
  const host = gatewayHost(gateway);
  return (
    <>
      <PageHeader title="Gateway">
        {gateway.configured &&
          user.state === "ok" &&
          user.data.permissions.includes("gateway:write") && (
            <Link href="/gateway/new" className={primaryButtonStyle}>
              Add endpoint
            </Link>
          )}
      </PageHeader>
      <p className="text-secondary mt-1 text-xs">
        Applications connect to an endpoint and stay there when the server
        behind it changes.
        {gateway.status &&
          ` Running since ${formatTime(gateway.status.started_at)}, on ports ${gateway.ports}.`}
      </p>
      {gateway.problem && (
        <Panel>
          <p className="text-warn">
            <span aria-hidden="true" className="font-mono">
              !
            </span>{" "}
            {gateway.problem}
          </p>
        </Panel>
      )}
      {endpoints.length === 0 ? (
        <Panel>No endpoints yet.</Panel>
      ) : (
        <Table
          label="Endpoints"
          columns={[
            "Endpoint",
            "Applications connect to",
            "Database",
            "Leads to",
            "State",
            "Connections",
          ]}
        >
          {endpoints.map((endpoint) => (
            <tr key={endpoint.id}>
              <RowHeader>
                <Link href={`/gateway/${endpoint.id}`} className="underline">
                  {endpoint.name}
                </Link>
                <span className="text-secondary mt-1 block text-xs">
                  {endpoint.role}
                </span>
              </RowHeader>
              <Cell>
                <span className="font-mono">
                  {host}:{endpoint.port}
                </span>
                {endpoint.settings.pool && (
                  <span className="mt-1 block text-xs">
                    Pooled: port {endpoint.settings.pool.listen}
                  </span>
                )}
              </Cell>
              <Cell>{endpoint.database}</Cell>
              <Cell>{endpoint.connection_name}</Cell>
              <Cell>
                <EndpointState endpoint={endpoint} gateway={gateway} />
              </Cell>
              <Cell>
                {liveStatus(endpoint.id, gateway)?.active ?? "Not known"}
              </Cell>
            </tr>
          ))}
        </Table>
      )}
      {unknown.length > 0 && (
        <Panel>
          <p className="text-warn">
            <span aria-hidden="true" className="font-mono">
              !
            </span>{" "}
            The gateway also serves endpoints that DBShift has no record of.
            They still carry connections, and DBShift does not change them.
          </p>
          <ul aria-label="Unknown endpoints" className="mt-2 space-y-1">
            {unknown.map(({ route }) => (
              <li key={route.id} className="font-mono break-all">
                {route.name}: port {route.listen} to {route.host}:{route.port}
              </li>
            ))}
          </ul>
        </Panel>
      )}
    </>
  );
}
