import type { State } from "./health";
import type { Endpoint, EndpointStatus, GatewayView } from "./types";

/** What the gateway says about an endpoint, if it answers and knows it. */
export function liveStatus(
  id: string,
  gateway: GatewayView,
): EndpointStatus | undefined {
  return gateway.status?.endpoints.find(({ route }) => route.id === id);
}

/** What happens to connections now. The gateway's word counts, not ours. */
export function endpointState(
  endpoint: Pick<Endpoint, "id" | "epoch" | "state" | "problem">,
  gateway: GatewayView,
): { state: State; text: string } {
  if (endpoint.problem)
    return { state: "attention", text: "Does not follow its route" };
  if (!gateway.status)
    return { state: "unknown", text: "The gateway does not answer" };
  const live = liveStatus(endpoint.id, gateway);
  if (endpoint.state === "removed")
    return { state: "attention", text: "Being removed" };
  if (!live || live.route.epoch !== endpoint.epoch)
    return { state: "attention", text: "Waiting for the gateway" };
  if (!live.listening) return { state: "down", text: "Port not available" };
  if (live.route.state === "closed")
    return { state: "attention", text: "Closed" };
  if (live.reachable === null) return { state: "unknown", text: "Checking" };
  return live.reachable
    ? { state: "ok", text: "Open" }
    : { state: "down", text: "Server not reachable" };
}

/** Endpoints the gateway serves although DBShift has no record of them. */
export function strays(
  endpoints: Pick<Endpoint, "id">[],
  gateway: GatewayView,
): EndpointStatus[] {
  const known = new Set(endpoints.map(({ id }) => id));
  return (gateway.status?.endpoints ?? []).filter(
    ({ route }) => route.state !== "removed" && !known.has(route.id),
  );
}

/** The host applications should use. */
export function gatewayHost(gateway: GatewayView): string {
  return gateway.host || gateway.status?.listen_host || "the gateway";
}
