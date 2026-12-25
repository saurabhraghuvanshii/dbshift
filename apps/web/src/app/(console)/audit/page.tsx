import type { Metadata } from "next";
import Link from "next/link";
import {
  buttonStyle,
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  RowHeader,
  Table,
} from "@/components/ui";
import { load } from "@/lib/api";
import { formatTime } from "@/lib/format";
import type { AuditRecord } from "@/lib/types";

export const metadata: Metadata = { title: "Audit" };

const outcomes: Record<AuditRecord["outcome"], [string, string]> = {
  success: ["✓ Success", "text-good"],
  denied: ["✕ Denied", "text-warn"],
  failed: ["✕ Failed", "text-bad"],
};

export default async function AuditPage({
  searchParams,
}: {
  searchParams: Promise<{ before?: string | string[] }>;
}) {
  const { before } = await searchParams;
  const older = typeof before === "string" && /^[1-9]\d{0,17}$/.test(before);
  const result = await load<{
    records: AuditRecord[];
    next_before: number | null;
  }>(`/v1/audit${older ? `?before=${before}` : ""}`);
  if (result.state !== "ok") {
    return (
      <>
        <PageHeader title="Audit" />
        <NotLoaded state={result.state} />
      </>
    );
  }
  const { records, next_before: next } = result.data;
  return (
    <>
      <PageHeader title="Audit">
        <a href="/v1/audit/export" download className={buttonStyle}>
          Download all
        </a>
      </PageHeader>
      {records.length === 0 ? (
        <Panel>No records.</Panel>
      ) : (
        <Table
          label="Audit log"
          columns={["Time", "Who", "Action", "Outcome", "Target and details"]}
        >
          {records.map((record) => {
            const [label, color] = outcomes[record.outcome];
            return (
              <tr key={record.id} className="align-top">
                <RowHeader>
                  <span className="whitespace-nowrap">
                    {formatTime(record.occurred_at)}
                  </span>
                </RowHeader>
                <Cell>{record.actor_label || record.actor_type}</Cell>
                <Cell>
                  <code>{record.action}</code>
                </Cell>
                <Cell>
                  <span className={`${color} whitespace-nowrap`}>{label}</span>
                </Cell>
                <Cell>
                  {record.reason && (
                    <p className="text-primary">{record.reason}</p>
                  )}
                  <code className="text-xs break-all">{record.target}</code>
                  {Object.entries(record.detail).map(([key, value]) => (
                    <p key={key} className="text-xs break-all">
                      {key}: {String(value)}
                    </p>
                  ))}
                </Cell>
              </tr>
            );
          })}
        </Table>
      )}
      <div className="mt-4 flex gap-2">
        {older && (
          <Link href="/audit" className={buttonStyle}>
            Newest
          </Link>
        )}
        {next && (
          <Link href={`/audit?before=${next}`} className={buttonStyle}>
            Older
          </Link>
        )}
      </div>
    </>
  );
}
