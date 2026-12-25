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
import { Verdict } from "@/components/verdict";
import { currentUser, load } from "@/lib/api";
import type { Migration } from "@/lib/types";

export const metadata: Metadata = { title: "Migrations" };

export default async function MigrationsPage() {
  const [user, result] = await Promise.all([
    currentUser(),
    load<{ migrations: Migration[] }>("/v1/migrations"),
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
        DBShift can check a plan for problems, but cannot run one yet.
      </p>
      {result.state !== "ok" ? (
        <NotLoaded state={result.state} />
      ) : result.data.migrations.length === 0 ? (
        <Panel>No migration plans yet.</Panel>
      ) : (
        <Table
          label="Migrations"
          columns={["Name", "From", "To", "Strategy", "Compatibility"]}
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
            </tr>
          ))}
        </Table>
      )}
    </>
  );
}
