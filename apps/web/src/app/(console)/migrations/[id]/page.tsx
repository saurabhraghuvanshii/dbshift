import type { Metadata } from "next";
import Link from "next/link";
import { DependencyImpact } from "@/components/dependency-impact";
import { ReplicationSection } from "@/components/replication";
import { NotLoaded, PageHeader, Panel, Section } from "@/components/ui";
import { Verdict } from "@/components/verdict";
import { currentUser, load } from "@/lib/api";
import { formatBytes, formatTime } from "@/lib/format";
import type { Check, Migration, Report } from "@/lib/types";
import { MigrationActions } from "./actions";
import { LiveUpdates } from "./live-updates";
import { RunSection } from "./run";

export const metadata: Metadata = { title: "Migration" };

const marks: Record<Check["status"], [string, string]> = {
  blocker: ["✕", "text-bad"],
  warning: ["!", "text-warn"],
  pass: ["✓", "text-good"],
};

function Checks({ checks }: { checks: Check[] }) {
  return (
    <ul className="border-line bg-panel divide-line mt-3 divide-y rounded-lg border text-sm">
      {checks.map((check) => {
        const [mark, color] = marks[check.status];
        return (
          <li key={check.id} className="flex gap-3 p-4">
            <span aria-hidden="true" className={`${color} w-3 font-mono`}>
              {mark}
            </span>
            <div className="min-w-0 space-y-1">
              <p>{check.title}</p>
              {check.detail && <p className="text-secondary">{check.detail}</p>}
              {check.evidence.length > 0 && (
                <ul className="text-secondary font-mono text-xs break-all">
                  {check.evidence.map((item) => (
                    <li key={item}>{item}</li>
                  ))}
                </ul>
              )}
              {check.fix && (
                <p>
                  <span className="text-secondary">What to do: </span>
                  {check.fix}
                </p>
              )}
            </div>
          </li>
        );
      })}
    </ul>
  );
}

function Results({ report }: { report: Report }) {
  const of = (status: Check["status"]) =>
    report.checks.filter((check) => check.status === status);
  const [blockers, warnings, passed] = [
    of("blocker"),
    of("warning"),
    of("pass"),
  ];
  const { capacity } = report;
  return (
    <>
      {blockers.length > 0 && (
        <Section title={`Blockers (${blockers.length})`}>
          <Checks checks={blockers} />
        </Section>
      )}
      {warnings.length > 0 && (
        <Section title={`Warnings (${warnings.length})`}>
          <Checks checks={warnings} />
        </Section>
      )}
      <Section title="What would move">
        <Panel>
          <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[12rem_1fr]">
            {[
              ["Databases", report.databases.join(", ") || "None"],
              [
                "Data size",
                capacity.data_bytes === null
                  ? "Not visible to the source role"
                  : formatBytes(capacity.data_bytes),
              ],
              ["Tables", capacity.tables],
              [
                "Largest table",
                capacity.largest_table
                  ? `${capacity.largest_table} (${formatBytes(capacity.largest_bytes)})`
                  : "None",
              ],
            ].map(([name, value]) => (
              <div key={name} className="sm:contents">
                <dt className="text-secondary">{name}</dt>
                <dd className="break-all">{value}</dd>
              </div>
            ))}
          </dl>
        </Panel>
      </Section>
      {passed.length > 0 && (
        <details className="mt-8">
          <summary className="cursor-pointer text-sm font-medium">
            Passed ({passed.length})
          </summary>
          <Checks checks={passed} />
        </details>
      )}
    </>
  );
}

export default async function MigrationPage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  const [user, result] = await Promise.all([
    currentUser(),
    load<Migration>(`/v1/migrations/${encodeURIComponent(id)}`),
  ]);
  if (result.state !== "ok") {
    return (
      <>
        <PageHeader title="Migration" />
        <NotLoaded state={result.state} />
      </>
    );
  }
  const migration = result.data;
  const { report, run } = migration;
  const permissions = user.state === "ok" ? user.data.permissions : [];
  return (
    <>
      <LiveUpdates id={migration.id} after={run?.events.at(-1)?.id ?? 0} />
      <PageHeader title={migration.name}>
        {permissions.includes("migrations:write") && !migration.replicating && (
          <MigrationActions id={migration.id} name={migration.name} />
        )}
      </PageHeader>
      <p className="text-secondary mt-1 text-sm">
        {migration.strategy === "physical" ? "Physical" : "Logical"} replication
        from{" "}
        <Link
          href={`/connections/${migration.source_id}`}
          className="underline"
        >
          {migration.source_name}
        </Link>
        {report && ` (${report.source_version})`} to{" "}
        <Link
          href={`/connections/${migration.target_id}`}
          className="underline"
        >
          {migration.target_name}
        </Link>
        {report && ` (${report.target_version})`}
      </p>
      <Panel>
        <p className="text-base" role="status" aria-label="Compatibility">
          <Verdict migration={migration} />
        </p>
        <p className="text-secondary mt-2">
          {!report || !migration.reported_at
            ? "Run the checks to compare both servers. They only read."
            : migration.report_stale
              ? "A connection changed after these checks ran. Run them again."
              : report.verdict === "blocked"
                ? "This plan cannot work as it is. Fix the blockers, then run the checks again."
                : "Nothing found that rules this plan out. That is not approval to cut over."}
        </p>
        {migration.reported_at && (
          <p className="text-secondary mt-2 text-xs">
            Checked {formatTime(migration.reported_at)}. The servers may have
            changed since.
          </p>
        )}
      </Panel>
      <RunSection migration={migration} permissions={permissions} />
      {migration.replicating && (
        <ReplicationSection id={migration.id} strategy={migration.strategy} />
      )}
      <DependencyImpact migration={migration} />
      {report && <Results report={report} />}
    </>
  );
}
