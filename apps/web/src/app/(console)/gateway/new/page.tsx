import type { Metadata } from "next";
import Link from "next/link";
import { NotLoaded, PageHeader, Panel } from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import type { Connection, Endpoint, GatewayView } from "@/lib/types";
import { EndpointForm } from "./endpoint-form";

export const metadata: Metadata = { title: "Add an endpoint" };

export default async function NewEndpointPage() {
  const [user, connections, endpoints] = await Promise.all([
    currentUser(),
    load<{ connections: Connection[] }>("/v1/connections"),
    load<{ endpoints: Endpoint[]; gateway: GatewayView }>("/v1/endpoints"),
  ]);
  const header = <PageHeader title="Add an endpoint" />;
  if (
    user.state !== "ok" ||
    connections.state !== "ok" ||
    endpoints.state !== "ok"
  ) {
    const forbidden = [connections.state, endpoints.state].includes(
      "forbidden",
    );
    return (
      <>
        {header}
        <NotLoaded state={forbidden ? "forbidden" : "unavailable"} />
      </>
    );
  }
  if (!user.data.permissions.includes("gateway:write")) {
    return (
      <>
        {header}
        <NotLoaded state="forbidden" />
      </>
    );
  }
  const { gateway } = endpoints.data;
  const [low = 0, high = 0] = gateway.ports.split("-").map(Number);
  const used = new Set(endpoints.data.endpoints.map(({ port }) => port));
  const ports = Array.from(
    { length: gateway.configured ? high - low + 1 : 0 },
    (_, i) => low + i,
  ).filter((port) => !used.has(port));
  const sources = connections.data.connections.filter(
    ({ purpose, discovery }) => purpose === "source" && !discovery.in_recovery,
  );
  return (
    <>
      {header}
      {!gateway.configured ? (
        <Panel>{gateway.problem}</Panel>
      ) : sources.length === 0 ? (
        <Panel>
          An endpoint leads to a source.{" "}
          <Link href="/connections/new" className="underline">
            Add a source connection
          </Link>{" "}
          first.
        </Panel>
      ) : ports.length === 0 ? (
        <Panel>All ports of the gateway, {gateway.ports}, are in use.</Panel>
      ) : (
        <EndpointForm sources={sources} ports={ports} />
      )}
    </>
  );
}
