import type { Metadata } from "next";
import Link from "next/link";
import { AutoRefresh } from "@/components/auto-refresh";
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
  const { pool, max_connections: limit } = endpoint.settings;
  const problem =
    endpoint.problem || gateway.problem || live?.problem || live?.pool?.problem;
  const host = gatewayHost(gateway);
  return (
    <>
      <AutoRefresh everyMs={3000} />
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
            [
              "Role",
              endpoint.role === "reader" ? "Reader, can be behind" : "Writer",
            ],
            ["Applications connect to", `${host}:${endpoint.port}`],
            ...(pool
              ? ([["Pooled applications", `${host}:${pool.listen}`]] as [
                  string,
                  string,
                ][])
              : []),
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
                [
                  "Open now",
                  limit ? `${live.active} of ${limit}` : live.active,
                ],
                ...(live.drain_until
                  ? ([["End at the latest", formatTime(live.drain_until)]] as [
                      string,
                      string,
                    ][])
                  : []),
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
              {live.broken &&
                " The server failed several times in a row, so connections are turned away at once until it answers."}
            </p>
          </>
        ) : (
          <Panel>The gateway has not reported any numbers.</Panel>
        )}
      </Section>

      {pool && (
        <Section title="Pool">
          <Facts
            facts={[
              ["Mode", pool.mode],
              ...(live?.pool
                ? ([
                    ["State", live.pool.paused ? "Paused" : "Running"],
                    [
                      "Applications connected",
                      `${live.pool.clients} of ${pool.max_clients}`,
                    ],
                    [
                      "Waiting for a connection",
                      live.pool.waiting
                        ? `${live.pool.waiting}, for up to ${live.pool.longest_wait.toFixed(1)} s`
                        : 0,
                    ],
                    [
                      "Server connections",
                      `${live.pool.servers_in_use} in use, ${live.pool.servers_idle} idle, at most ${pool.size} per role`,
                    ],
                    ["Transactions", live.pool.transactions],
                  ] as [string, string | number][])
                : []),
            ]}
          />
          <p className="text-secondary mt-2 text-xs">
            The pool decrypts what goes through it. Port {endpoint.port} stays
            encrypted from the application to the server.
          </p>
        </Section>
      )}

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
