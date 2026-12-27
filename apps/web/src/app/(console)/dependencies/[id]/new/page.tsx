import type { Metadata } from "next";
import { NotLoaded, PageHeader } from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import type { Connection } from "@/lib/types";
import { DeclareForm } from "./declare-form";

export const metadata: Metadata = { title: "Declare an application" };

export default async function DeclarePage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  const [user, connection] = await Promise.all([
    currentUser(),
    load<Connection>(`/v1/connections/${encodeURIComponent(id)}`),
  ]);
  if (user.state !== "ok" || connection.state !== "ok") {
    return (
      <>
        <PageHeader title="Declare an application" />
        <NotLoaded
          state={connection.state === "forbidden" ? "forbidden" : "unavailable"}
        />
      </>
    );
  }
  if (!user.data.permissions.includes("connections:write")) {
    return (
      <>
        <PageHeader title="Declare an application" />
        <NotLoaded state="forbidden" />
      </>
    );
  }
  return (
    <>
      <PageHeader title={`Declare an application of ${connection.data.name}`} />
      <DeclareForm
        connectionId={id}
        databases={connection.data.discovery.databases.map(({ name }) => name)}
      />
    </>
  );
}
