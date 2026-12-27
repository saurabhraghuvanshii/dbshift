import type { Metadata } from "next";
import Link from "next/link";
import { Alerts } from "@/components/alerts";
import { Chart } from "@/components/chart";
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
import { segments, slotState } from "@/lib/servers";
import type { Measured, Reader, ServerDetail } from "@/lib/types";
import { LimitsDialog } from "./limits";

export const metadata: Metadata = { title: "Server" };

const unknown = "Not known";
const bytes = (value: number | null) =>
  value === null ? unknown : formatBytes(value);
const rate = (value: number | null | undefined) =>
  value == null ? unknown : `${formatBytes(Math.round(value))}/s`;
const when = (at: string | null) => (at ? formatTime(at) : "Never");

function facts({ server, ...measured }: Measured): [string, string][] {
  const { archive } = server;
  return [
    ["Role", server.in_recovery ? "Standby" : "Primary"],
    [
      server.in_recovery ? "Replayed up to" : "Position",
      `${server.position ?? unknown}, timeline ${server.timeline}`,
    ],
    [
      server.in_recovery ? "Replays WAL at" : "Writes WAL at",
      rate(measured.wal_per_second),
    ],
    ["WAL on disk", bytes(server.wal_dir_bytes)],
    [
      "Free disk space",
      measured.disk_free_bytes === null
        ? measured.agent_problem || "Not known without an agent"
        : `${formatBytes(measured.disk_free_bytes)}${
            measured.disk_total_bytes === null
              ? ""
              : ` of ${formatBytes(measured.disk_total_bytes)}`
          }`,
    ],
    [
      "max_slot_wal_keep_size",
      server.slot_limit_bytes === null
        ? "No limit"
        : formatBytes(server.slot_limit_bytes),
    ],
    [
      "Archiving",
      archive.mode === "off"
        ? "Off"
        : archive.configured
          ? "On"
          : "On, but nothing to archive with is set",
    ],
    ...(archive.mode === "off"
      ? []
      : ([
          [
            "Files waiting",
            archive.waiting === null ? unknown : String(archive.waiting),
          ],
          [
            "Last archived",
            `${when(archive.last_archived)}, ${archive.archived} so far`,
          ],
          [
            "Last failure",
            `${when(archive.last_failed)}, ${archive.failed} so far`,
          ],
        ] as [string, string][])),
  ];
}

const stages: [string, keyof Reader & `${string}_behind`, keyof Reader][] = [
  ["Sent", "sent_behind", "sent"],
  ["Written", "write_behind", "written"],
  ["Flushed", "flush_behind", "flushed"],
  ["Applied", "replay_behind", "replayed"],
];

export default async function ServerPage({
  params,
  searchParams,
}: {
  params: Promise<{ id: string }>;
  searchParams: Promise<{ hours?: string }>;
}) {
  const [{ id }, query] = await Promise.all([params, searchParams]);
  const hours = query.hours === "24" ? 24 : 1;
  const [user, result] = await Promise.all([
    currentUser(),
    load<ServerDetail>(`/v1/servers/${encodeURIComponent(id)}?hours=${hours}`),
  ]);
  if (result.state !== "ok") {
    return (
      <>
        <PageHeader title="Server" />
        <NotLoaded state={result.state} />
      </>
    );
  }
  const server = result.data;
  const { measured } = server;
  // The end of the axis is the latest known moment, so a server that stopped
  // answering is not drawn as if it were measured until now.
  const to = Math.max(
    Date.parse(server.measured_at ?? "1970-01-02"),
    ...server.samples.map(({ at }) => Date.parse(at)),
  );
  const from = to - hours * 3_600_000;
  const history = (key: Parameters<typeof segments>[1]) =>
    segments(
      server.samples.filter(({ at }) => Date.parse(at) >= from),
      key,
      server.interval_seconds,
    );
  return (
    <>
      <PageHeader title={server.name}>
        {user.state === "ok" &&
          user.data.permissions.includes("connections:write") && (
            <LimitsDialog
              // New limits must reach the fields of the closed dialog.
              key={`${server.limits.wal_bytes} ${server.limits.lag_bytes}`}
              id={server.id}
              limits={server.limits}
            />
          )}
      </PageHeader>
      <p className="text-secondary mt-1 text-xs">
        {server.measured_at
          ? `Measured ${formatTime(server.measured_at)}, about every 15 seconds.`
          : "Not measured yet."}{" "}
        Alerts above {formatBytes(server.limits.wal_bytes)} of WAL on disk or{" "}
        {formatBytes(server.limits.lag_bytes)} of lag.
      </p>
      {server.problem && (
        <Panel>
          <p className="text-warn">
            ! The latest measurement failed: {server.problem}
          </p>
          {measured && (
            <p className="text-secondary mt-2">
              Everything below is older. It may no longer be true.
            </p>
          )}
        </Panel>
      )}

      <Section title="Alerts">
        <Alerts
          label="Alerts"
          alerts={server.alerts}
          link={false}
          none={
            measured && !server.problem
              ? "Nothing needs attention."
              : "Not known: this server is not being measured."
          }
        />
      </Section>

      {measured && (
        <>
          {!measured.server.full_view && (
            <Panel>
              The role DBShift uses here lacks <code>pg_monitor</code>, so
              PostgreSQL hides some values. To see them:{" "}
              <code>GRANT pg_monitor TO …</code>
            </Panel>
          )}
          <Section title="Slots keep WAL on this server">
            <p className="text-secondary mt-1 text-xs">
              Disk space that is used until the reader confirms it. A slot that
              nobody reads keeps more and more. DBShift never deletes one by
              itself.
            </p>
            {measured.server.slots.length === 0 ? (
              <Panel>No replication slots.</Panel>
            ) : (
              <Table
                label="Slots"
                columns={["Slot", "State", "WAL kept", "Made by"]}
              >
                {measured.server.slots.map((slot) => {
                  const { bad, text } = slotState(slot);
                  const owner = server.slot_owners[slot.name];
                  return (
                    <tr key={slot.name}>
                      <RowHeader>
                        <span className="font-mono break-all">{slot.name}</span>
                        <span className="text-secondary mt-1 block text-xs">
                          {slot.type}
                          {slot.database && `, ${slot.database}`}
                        </span>
                      </RowHeader>
                      <Cell>
                        <span className={bad ? "text-warn" : "text-good"}>
                          {bad ? "!" : "✓"} {text}
                        </span>
                        {slot.inactive_since && (
                          <span className="mt-1 block text-xs">
                            Since {formatTime(slot.inactive_since)}
                          </span>
                        )}
                      </Cell>
                      <Cell>
                        {slot.retained_bytes === null
                          ? "None"
                          : formatBytes(slot.retained_bytes)}
                        {slot.safe_bytes !== null && (
                          <span className="mt-1 block text-xs">
                            Safe for {formatBytes(Math.max(slot.safe_bytes, 0))}{" "}
                            more
                          </span>
                        )}
                      </Cell>
                      <Cell>
                        {owner ? (
                          <>
                            <Link
                              href={`/migrations/${owner.migration_id}`}
                              className="underline"
                            >
                              {owner.migration_name}
                            </Link>
                            {owner.active
                              ? ", in progress"
                              : ", which has ended"}
                          </>
                        ) : (
                          "No migration DBShift knows"
                        )}
                      </Cell>
                    </tr>
                  );
                })}
              </Table>
            )}
          </Section>

          <Section title="Readers can be behind">
            <p className="text-secondary mt-1 text-xs">
              WAL that a standby or subscription still has to handle. The first
              large number from the left shows where it waits.
            </p>
            {measured.server.senders.length === 0 ? (
              <Panel>
                Nobody reads WAL from this server now, so there is no lag to
                measure.
              </Panel>
            ) : (
              <Table
                label="Readers"
                columns={[
                  "Reader",
                  "State",
                  ...stages.map(([name]) => name),
                  "Applies at",
                ]}
              >
                {measured.server.senders.map((reader) => (
                  <tr key={reader.pid}>
                    <RowHeader>
                      <span className="font-mono break-all">
                        {reader.slot || reader.application || reader.pid}
                      </span>
                    </RowHeader>
                    <Cell>{reader.state || unknown}</Cell>
                    {stages.map(([name, behind, position]) => (
                      <Cell key={name}>
                        <span className="whitespace-nowrap">
                          {bytes(reader[behind])}
                        </span>
                        <span className="mt-1 block font-mono text-xs">
                          {reader[position]}
                        </span>
                      </Cell>
                    ))}
                    <Cell>
                      <span className="whitespace-nowrap">
                        {rate(measured.replayed_per_second[reader.pid])}
                      </span>
                      {reader.replay_delay_ms !== null && (
                        <span className="mt-1 block text-xs">
                          {reader.replay_delay_ms} ms delay
                        </span>
                      )}
                    </Cell>
                  </tr>
                ))}
              </Table>
            )}
          </Section>

          <Section title="History">
            <nav
              aria-label="Time range"
              className="text-secondary mt-2 flex gap-4 text-sm"
            >
              {([1, 24] as const).map((choice) => (
                <Link
                  key={choice}
                  href={`/replication/${server.id}?hours=${choice}`}
                  aria-current={choice === hours ? "true" : undefined}
                  className={
                    choice === hours ? "text-primary underline" : "underline"
                  }
                >
                  {choice === 1 ? "1 hour" : "24 hours"}
                </Link>
              ))}
            </nav>
            <div className="mt-3 grid gap-3 lg:grid-cols-2">
              <Chart
                title="WAL kept for slots"
                note="The slot that keeps most"
                lines={history("kept_bytes")}
                from={from}
                to={to}
              />
              <Chart
                title="Lag"
                note="The reader that has applied least"
                lines={history("behind_bytes")}
                from={from}
                to={to}
              />
              <Chart
                title="WAL on disk"
                note="Everything in the WAL directory"
                lines={history("wal_dir_bytes")}
                from={from}
                to={to}
              />
              <Chart
                title={
                  measured.server.in_recovery ? "WAL replayed" : "WAL written"
                }
                note="Between two measurements"
                lines={history("wal_per_second")}
                from={from}
                to={to}
                perSecond
              />
            </div>
            <p className="text-secondary mt-2 text-xs">
              Each point is the highest value within{" "}
              {hours === 1 ? "30 seconds" : "5 minutes"}. A break in a line
              means that nothing could be measured.
            </p>
          </Section>

          <Section title="WAL and disk">
            <Panel>
              <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[14rem_1fr]">
                {facts(measured).map(([name, value]) => (
                  <div key={name} className="sm:contents">
                    <dt className="text-secondary">{name}</dt>
                    <dd className="font-mono break-words">{value}</dd>
                  </div>
                ))}
              </dl>
            </Panel>
          </Section>
        </>
      )}

      <Section title="Resolved in the last 30 days">
        <Alerts
          label="Resolved alerts"
          alerts={server.resolved}
          link={false}
          none="None."
        />
      </Section>
    </>
  );
}
