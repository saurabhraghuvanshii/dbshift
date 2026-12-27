import { AutoRefresh } from "@/components/auto-refresh";
import { Panel, Section } from "@/components/ui";
import { load } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import {
  copyProgress,
  databaseState,
  replicationState,
  type State,
} from "@/lib/replication";
import type {
  LogicalReplication,
  Plan,
  Replication,
  Sender,
} from "@/lib/types";

const marks = {
  good: ["✓", "text-good"],
  busy: ["›", "text-primary"],
  bad: ["!", "text-warn"],
} as const;

/** One line on how replication is going. */
export function ReplicationState({ state: { level, text } }: { state: State }) {
  const [mark, color] = marks[level];
  return (
    <span className={color}>
      {mark} {text}
    </span>
  );
}

const unknown = "Not known";

function bytes(value: number | null | undefined) {
  return value === null || value === undefined ? unknown : formatBytes(value);
}

function NotMeasured() {
  return (
    <Section title="Replication">
      <Panel>Replication could not be measured just now.</Panel>
    </Section>
  );
}

function Facts({ facts }: { facts: [string, string][] }) {
  return (
    <dl className="mt-3 grid gap-x-6 gap-y-3 sm:grid-cols-[14rem_1fr]">
      {facts.map(([name, value]) => (
        <div key={name} className="sm:contents">
          <dt className="text-secondary">{name}</dt>
          <dd className="font-mono break-all">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

/** Where a delay arises: the first stage with a large number. */
function stageFacts(sender: Sender | null | undefined): [string, string][] {
  return [
    ["Not yet sent", bytes(sender?.sent_behind)],
    ["Not yet written there", bytes(sender?.write_behind)],
    ["Not yet flushed to disk there", bytes(sender?.flush_behind)],
  ];
}

function slotFacts(
  source: Pick<NonNullable<Replication["source"]>, "slot"> | null,
): [string, string][] {
  return [
    [
      "WAL kept on the source",
      source?.slot ? bytes(source.slot.retained_bytes) : unknown,
    ],
    [
      "Replication slot",
      source
        ? source.slot
          ? `${source.slot.active ? "in use" : "not in use"}, ${source.slot.wal_status || "no WAL reserved"}`
          : "missing"
        : unknown,
    ],
  ];
}

const time = (at: string) => new Date(at).toISOString().slice(11, 19);

/** What both servers of a live run say right now. */
export function ReplicationSection({
  id,
  strategy,
}: Pick<Plan, "id" | "strategy">) {
  return strategy === "logical" ? <Logical id={id} /> : <Physical id={id} />;
}

async function Logical({ id }: { id: string }) {
  const result = await load<LogicalReplication>(
    `/v1/migrations/${encodeURIComponent(id)}/replication`,
  );
  if (result.state !== "ok") return <NotMeasured />;
  const { databases, measured_at } = result.data;
  return (
    <Section title="Replication">
      <AutoRefresh everyMs={3000} />
      {databases.map((database) => {
        const { name, source, target } = database;
        return (
          <Panel key={name}>
            <h3 className="font-mono break-all">{name}</h3>
            <p
              className="mt-1 text-base"
              role="status"
              aria-label={`Replication of ${name}`}
            >
              <ReplicationState state={databaseState(database)} />
            </p>
            {database.source_problem && (
              <p className="mt-2">Source: {database.source_problem}</p>
            )}
            {database.target_problem && (
              <p className="mt-2">Target: {database.target_problem}</p>
            )}
            <Facts
              facts={[
                [
                  "Tables copied",
                  target
                    ? `${target.ready_tables} of ${target.tables}`
                    : unknown,
                ],
                [
                  "Not yet confirmed by the target",
                  bytes(source?.confirmed_behind),
                ],
                ...stageFacts(source?.sender),
                ["Source position", source?.position ?? unknown],
                [
                  "Errors so far",
                  target
                    ? `${target.copy_errors} while copying, ${target.apply_errors} while applying`
                    : unknown,
                ],
                ...slotFacts(source),
              ]}
            />
          </Panel>
        );
      })}
      <p className="text-secondary mt-3 text-xs">
        Measured {time(measured_at)} UTC. WAL kept for the slots uses disk space
        on the source, and grows while the target is away. PostgreSQL tries
        again after an error, so a restart of the source also adds to the count.
      </p>
    </Section>
  );
}

async function Physical({ id }: { id: string }) {
  const result = await load<Replication>(
    `/v1/migrations/${encodeURIComponent(id)}/replication`,
  );
  if (result.state !== "ok") return <NotMeasured />;
  const measured = result.data;
  const { source, target, agent } = measured;
  const progress = copyProgress(agent);
  const facts: [string, string][] = target
    ? [
        ...stageFacts(source?.sender),
        ["Not yet visible on the target", bytes(source?.sender?.replay_behind)],
        [
          "Delay",
          source?.sender
            ? source.sender.replay_delay_ms === null
              ? "Nothing to measure"
              : `${source.sender.replay_delay_ms} ms`
            : unknown,
        ],
        ["Source position", source?.position ?? unknown],
        ["Target has replayed", target.replayed ?? unknown],
        [
          "Timelines",
          `source ${source?.timeline ?? "?"}, target ${target.timeline}`,
        ],
      ]
    : [];
  return (
    <Section title="Replication">
      <AutoRefresh everyMs={3000} />
      <Panel>
        <p className="text-base" role="status" aria-label="Replication">
          <ReplicationState state={replicationState(measured)} />
        </p>
        {progress && (
          <div className="mt-3">
            <progress
              className="h-2 w-full"
              aria-label="Copied"
              max={progress.total}
              value={progress.copied}
            />
            <p className="text-secondary mt-1">
              {formatBytes(progress.copied)} of about{" "}
              {formatBytes(progress.total)}
            </p>
          </div>
        )}
        {[
          ["Source", measured.source_problem],
          ["Target", measured.target_problem],
          ["Agent", measured.agent_problem],
        ].map(
          ([name, problem]) =>
            problem && (
              <p key={name} className="mt-2">
                {name}: {problem}
              </p>
            ),
        )}
        <Facts facts={[...facts, ...slotFacts(source)]} />
        <p className="text-secondary mt-3 text-xs">
          Measured {time(measured.measured_at)} UTC. WAL kept for the slot uses
          disk space on the source, and grows while the target is away.
        </p>
      </Panel>
    </Section>
  );
}
