import type { Metadata } from "next";
import { NotLoaded, PageHeader } from "@/components/ui";
import { currentUser } from "@/lib/api";
import { ConnectionForm } from "../connection-form";

export const metadata: Metadata = { title: "Add connection" };

export default async function NewConnectionPage() {
  const user = await currentUser();
  const allowed =
    user.state === "ok" && user.data.permissions.includes("connections:write");
  return (
    <>
      <PageHeader title="Add connection" />
      {allowed ? (
        <ConnectionForm />
      ) : (
        <NotLoaded state={user.state === "ok" ? "forbidden" : "unavailable"} />
      )}
    </>
  );
}
