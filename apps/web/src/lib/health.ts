export type State = "ok" | "attention" | "down" | "unknown";

export type Component = { name: string; state: State; detail: string };

type Check = { name: string; status: "pass" | "fail"; detail?: string };
type Readiness = { status: "ready" | "not_ready"; checks: Check[] };

const timeoutMs = 3000;

function isReadiness(value: unknown, service: string): value is Readiness {
  if (typeof value !== "object" || value === null) return false;
  const body = value as Record<string, unknown>;
  return (
    body.service === service &&
    (body.status === "ready" || body.status === "not_ready") &&
    Array.isArray(body.checks) &&
    body.checks.every(
      (check: unknown) =>
        typeof check === "object" &&
        check !== null &&
        "name" in check &&
        "status" in check &&
        (check.status === "pass" || check.status === "fail"),
    )
  );
}

/** Returns undefined when the service cannot be reached or is not ours. */
async function readiness(
  baseUrl: string,
  service: string,
): Promise<Readiness | undefined> {
  try {
    const response = await fetch(new URL("/readyz", baseUrl), {
      cache: "no-store",
      signal: AbortSignal.timeout(timeoutMs),
    });
    const body: unknown = await response.json();
    return isReadiness(body, service) ? body : undefined;
  } catch {
    return undefined;
  }
}

export async function checkComponents(
  controlPlaneUrl: string,
  gatewayUrl: string,
): Promise<Component[]> {
  const [controlPlane, gateway] = await Promise.all([
    readiness(controlPlaneUrl, "control-plane"),
    readiness(gatewayUrl, "gateway"),
  ]);
  const database = controlPlane?.checks.find(
    (check) => check.name === "metadata_database",
  );
  const failedGatewayCheck = gateway?.checks.find(
    (check) => check.status === "fail",
  );

  return [
    controlPlane
      ? { name: "Control plane", state: "ok", detail: "Responding" }
      : { name: "Control plane", state: "down", detail: "Not responding" },
    !database
      ? {
          name: "Metadata database",
          state: "unknown",
          detail: "Only the control plane can check this",
        }
      : database.status === "pass"
        ? {
            name: "Metadata database",
            state: "ok",
            detail: "Connected, schema is current",
          }
        : {
            name: "Metadata database",
            state: "down",
            detail: database.detail ?? "Check failed",
          },
    !gateway
      ? { name: "Gateway", state: "down", detail: "Not responding" }
      : gateway.status === "ready"
        ? { name: "Gateway", state: "ok", detail: "Ready" }
        : {
            name: "Gateway",
            state: "attention",
            detail: failedGatewayCheck?.detail ?? "Not ready",
          },
  ];
}

const severity: readonly State[] = ["ok", "attention", "unknown", "down"];

export function worstState(components: readonly Component[]): State {
  return components.reduce<State>(
    (worst, { state }) =>
      severity.indexOf(state) > severity.indexOf(worst) ? state : worst,
    "ok",
  );
}
