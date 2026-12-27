import type { Metadata } from "next";
import { NotLoaded, PageHeader } from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import { freePorts } from "@/lib/gateway";
import type { Endpoint, EndpointDetail } from "@/lib/types";
import { SettingsForm } from "./settings-form";

export const metadata: Metadata = { title: "Limits and pool" };

export default async function EndpointSettingsPage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  const [user, endpoint, all] = await Promise.all([
    currentUser(),
    load<EndpointDetail>(`/v1/endpoints/${encodeURIComponent(id)}`),
    load<{ endpoints: Endpoint[] }>("/v1/endpoints"),
  ]);
  const allowed =
    user.state === "ok" && user.data.permissions.includes("gateway:write");
  if (endpoint.state !== "ok" || all.state !== "ok" || !allowed) {
    const forbidden =
      endpoint.state === "forbidden" || (user.state === "ok" && !allowed);
    return (
      <>
        <PageHeader title="Limits and pool" />
        <NotLoaded state={forbidden ? "forbidden" : "unavailable"} />
      </>
    );
  }
  const { gateway, settings } = endpoint.data;
  const ports = freePorts(gateway.ports, all.data.endpoints);
  return (
    <>
      <PageHeader title={`Limits and pool of ${endpoint.data.name}`} />
      <SettingsForm
        endpoint={endpoint.data}
        ports={settings.pool ? [settings.pool.listen, ...ports] : ports}
        problem={
          gateway.status ? gateway.status.pooler.problem : gateway.problem
        }
      />
    </>
  );
}
