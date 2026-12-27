import type { Metadata } from "next";
import Link from "next/link";
import { EndpointState } from "@/components/endpoint-state";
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
import { gatewayHost, liveStatus } from "@/lib/gateway";
import type { EndpointDetail } from "@/lib/types";
import { EndpointActions } from "./actions";

export const metadata: Metadata = { title: "Endpoint" };

function Facts({ facts }: { facts: [string, string | number][] }) {
  return (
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
  );
}

export default async function EndpointPage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  const [user, result] = await Promise.all([
    currentUser(),
    load<EndpointDetail>(`/v1/endpoints/${encodeURIComponent(id)}`),
  ]);
  if (result.state !== "ok") {
    return (
      <>
        <PageHeader title="Endpoint" />
        <NotLoaded state={result.state} />
      </>
    );
  }
  const endpoint = result.data;
  const { gateway } = endpoint;
  const live = liveStatus(endpoint.id, gateway);
  const problem = endpoint.problem || gateway.problem || live?.problem;
  const host = gatewayHost(gateway);
  return (
    <>
      <PageHeader title={endpoint.name}>
        {endpoint.state !== "removed" &&
          user.state === "ok" &&
          user.data.permissions.includes("gateway:write") && (
            <EndpointActions endpoint={endpoint} active={live?.active} />
          )}
      </PageHeader>
      <p role="status" aria-label="Endpoint" className="mt-1 text-sm">
        <EndpointState endpoint={endpoint} gateway={gateway} />
      </p>
      {problem && (
        <Panel>
          <p className="text-warn">
            <span aria-hidden="true" className="font-mono">
              !
            </span>{" "}
            {problem}
          </p>
        </Panel>
      )}

      <Section title="Route">
        <Facts
          facts={[
            ["Applications connect to", `${host}:${endpoint.port}`],
            ["Database", endpoint.database],
            ["Leads to", `${endpoint.backend_host}:${endpoint.backend_port}`],
            ["Epoch", endpoint.epoch],
            [
              "Confirmed by the gateway",
              endpoint.acked_at ? formatTime(endpoint.acked_at) : "Not yet",
            ],
          ]}
        />
        <p className="text-secondary mt-2 text-xs">
          The server is{" "}
          <Link
            href={`/connections/${endpoint.connection_id}`}
            className="underline"
          >
            {endpoint.connection_name}
          </Link>
          . TLS passes through the gateway, so with sslmode=verify-full the
          server&apos;s certificate must include {host}.
        </p>
      </Section>

      <Section title="Connections">
        {live && gateway.status ? (
          <>
            <Facts
              facts={[
                ["Open now", live.active],
                ["Accepted", live.total],
                ["Turned away", live.refused],
                ["Server not reached", live.failed],
                ["From applications", formatBytes(live.bytes_in)],
                ["To applications", formatBytes(live.bytes_out)],
              ]}
            />
            <p className="text-secondary mt-2 text-xs">
              Counted since the gateway started,{" "}
              {formatTime(gateway.status.started_at)}.
            </p>
          </>
        ) : (
          <Panel>The gateway has not reported any numbers.</Panel>
        )}
      </Section>

      <Section title="Route history">
        <Table
          label="Route history"
          columns={["Epoch", "State", "Server", "By", "Reason", "Confirmed"]}
        >
          {endpoint.epochs.map((route) => (
            <tr key={route.epoch}>
              <RowHeader>{route.epoch}</RowHeader>
              <Cell>{route.state}</Cell>
              <Cell>
                <span className="font-mono">
                  {route.host}:{route.port}
                </span>
              </Cell>
              <Cell>{route.actor}</Cell>
              <Cell>{route.reason}</Cell>
              <Cell>
                {route.acked_at ? formatTime(route.acked_at) : "Not confirmed"}
              </Cell>
            </tr>
          ))}
        </Table>
      </Section>
    </>
  );
}
