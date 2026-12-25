import type { Metadata } from "next";
import Link from "next/link";
import { NotLoaded, PageHeader, Panel } from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import type { Connection } from "@/lib/types";
import { PlanForm } from "./plan-form";

export const metadata: Metadata = { title: "Plan a migration" };

export default async function NewMigrationPage() {
  const [user, result] = await Promise.all([
    currentUser(),
    load<{ connections: Connection[] }>("/v1/connections"),
  ]);
  const header = <PageHeader title="Plan a migration" />;
  if (result.state !== "ok" || user.state !== "ok") {
    return (
      <>
        {header}
        <NotLoaded
          state={result.state === "forbidden" ? "forbidden" : "unavailable"}
        />
      </>
    );
  }
  if (!user.data.permissions.includes("migrations:write")) {
    return (
      <>
        {header}
        <NotLoaded state="forbidden" />
      </>
    );
  }
  const { connections } = result.data;
  const sources = connections.filter(({ purpose }) => purpose === "source");
  const targets = connections.filter(({ purpose }) => purpose === "target");
  return (
    <>
      {header}
      {sources.length > 0 && targets.length > 0 ? (
        <PlanForm sources={sources} targets={targets} />
      ) : (
        <Panel>
          A plan needs one source and one target.{" "}
          <Link href="/connections/new" className="underline">
            Add a {sources.length === 0 ? "source" : "target"} connection
          </Link>{" "}
          first.
        </Panel>
      )}
    </>
  );
}
