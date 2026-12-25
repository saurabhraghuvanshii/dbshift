import type { Metadata } from "next";
import { NotLoaded, PageHeader } from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import type { Connection } from "@/lib/types";
import { ConnectionForm } from "../../connection-form";

export const metadata: Metadata = { title: "Edit connection" };

export default async function EditConnectionPage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  const [user, connection] = await Promise.all([
    currentUser(),
    load<Connection>(`/v1/connections/${encodeURIComponent(id)}`),
  ]);
  const allowed =
    user.state === "ok" && user.data.permissions.includes("connections:write");
  return (
    <>
      <PageHeader title="Edit connection" />
      {connection.state !== "ok" ? (
        <NotLoaded state={connection.state} />
      ) : allowed ? (
        <ConnectionForm connection={connection.data} />
      ) : (
        <NotLoaded state="forbidden" />
      )}
    </>
  );
}
