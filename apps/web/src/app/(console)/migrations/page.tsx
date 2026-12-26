import type { Metadata } from "next";
import Link from "next/link";
import {
  Cell,
  NotLoaded,
  PageHeader,
  Panel,
  primaryButtonStyle,
  RowHeader,
  Table,
} from "@/components/ui";
import { RunState } from "@/components/run-state";
import { Verdict } from "@/components/verdict";
import { currentUser, load } from "@/lib/api";
import type { Plan } from "@/lib/types";

export const metadata: Metadata = { title: "Migrations" };

export default async function MigrationsPage() {
  const [user, result] = await Promise.all([
    currentUser(),
    load<{ migrations: Plan[] }>("/v1/migrations"),
  ]);
  const canWrite =
    user.state === "ok" && user.data.permissions.includes("migrations:write");
  return (
    <>
      <PageHeader title="Migrations">
        {canWrite && (
          <Link href="/migrations/new" className={primaryButtonStyle}>
            Plan a migration
          </Link>
        )}
      </PageHeader>
      <p className="text-secondary mt-1 text-sm">
        DBShift can copy a whole server or single databases, and keep the copy
        up to date. It cannot cut over yet, so your source stays in charge.
      </p>
      {result.state !== "ok" ? (
        <NotLoaded state={result.state} />
      ) : result.data.migrations.length === 0 ? (
        <Panel>No migration plans yet.</Panel>
      ) : (
        <Table
          label="Migrations"
          columns={["Name", "From", "To", "Strategy", "Compatibility", "Run"]}
        >
          {result.data.migrations.map((migration) => (
            <tr key={migration.id}>
              <RowHeader>
                <Link
                  href={`/migrations/${migration.id}`}
                  className="underline"
                >
                  {migration.name}
                </Link>
              </RowHeader>
              <Cell>{migration.source_name}</Cell>
              <Cell>{migration.target_name}</Cell>
              <Cell>{migration.strategy}</Cell>
              <Cell>
                <Verdict migration={migration} />
              </Cell>
              <Cell>
                <RunState state={migration.run_state} />
              </Cell>
            </tr>
          ))}
        </Table>
      )}
    </>
  );
}
