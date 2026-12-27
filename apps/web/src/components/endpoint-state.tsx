import { endpointState } from "@/lib/gateway";
import type { Endpoint, GatewayView } from "@/lib/types";
import { stateStyles } from "./status";

export function EndpointState({
  endpoint,
  gateway,
}: {
  endpoint: Endpoint;
  gateway: GatewayView;
}) {
  const { state, text } = endpointState(endpoint, gateway);
  const { symbol, color } = stateStyles[state];
  return (
    <span className={color}>
      <span aria-hidden="true" className="font-mono">
        {symbol}
      </span>{" "}
      {text}
    </span>
  );
}
