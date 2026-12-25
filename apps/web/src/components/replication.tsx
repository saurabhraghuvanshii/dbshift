import { AutoRefresh } from "@/components/auto-refresh";
import { Panel, Section } from "@/components/ui";
import { load } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import { copyProgress, replicationState } from "@/lib/replication";
import type { Replication } from "@/lib/types";

const marks = {
  good: ["✓", "text-good"],
  busy: ["›", "text-primary"],
  bad: ["!", "text-warn"],
} as const;

/** One line on how replication is going. */
export function ReplicationState({ measured }: { measured: Replication }) {
  const { level, text } = replicationState(measured);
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

/** What both servers of a live run say right now. */
export async function ReplicationSection({ id }: { id: string }) {
  const result = await load<Replication>(
    `/v1/migrations/${encodeURIComponent(id)}/replication`,
  );
  if (result.state !== "ok") {
    return (
      <Section title="Replication">
        <Panel>Replication could not be measured just now.</Panel>
      </Section>
    );
  }
  const measured = result.data;
  const { source, target, agent } = measured;
  const progress = copyProgress(agent);
  const facts: [string, string][] = target
    ? [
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
          <ReplicationState measured={measured} />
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
        <dl className="mt-3 grid gap-x-6 gap-y-3 sm:grid-cols-[14rem_1fr]">
          {[
            ...facts,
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
          ].map(([name, value]) => (
            <div key={name} className="sm:contents">
              <dt className="text-secondary">{name}</dt>
              <dd className="font-mono break-all">{value}</dd>
            </div>
          ))}
        </dl>
        <p className="text-secondary mt-3 text-xs">
          Measured {new Date(measured.measured_at).toISOString().slice(11, 19)}{" "}
          UTC. WAL kept for the slot uses disk space on the source, and grows
          while the target is away.
        </p>
      </Panel>
    </Section>
  );
}
