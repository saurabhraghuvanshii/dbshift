import { expect, test } from "vitest";
import { endpointState, freePorts, gatewayHost, strays } from "./gateway";
import type { Endpoint, EndpointStatus, GatewayView } from "./types";

const live: EndpointStatus = {
  route: {
    id: "a",
    name: "app",
    listen: 6432,
    state: "open",
    host: "db",
    port: 5432,
    epoch: 2,
  },
  listening: true,
  reachable: true,
  checked_at: null,
  problem: "",
  broken: false,
  drain_until: null,
  pool: null,
  active: 0,
  total: 0,
  refused: 0,
  failed: 0,
  bytes_in: 0,
  bytes_out: 0,
};
const view = (...endpoints: EndpointStatus[]): GatewayView => ({
  configured: true,
  problem: "",
  status: {
    started_at: "",
    listen_host: "127.0.0.1",
    pooler: { version: "1.26.2", problem: "" },
    endpoints,
  },
  ports: "6432-6441",
  host: "",
});
const endpoint = { id: "a", epoch: 2, state: "open" as const, problem: "" };

test("an endpoint is open only if the gateway says so", () => {
  const text = (changes: Partial<EndpointStatus>, wanted = endpoint) =>
    endpointState(wanted, view({ ...live, ...changes })).text;
  expect(text({})).toBe("Open");
  expect(text({ reachable: null })).toBe("Checking");
  expect(text({ reachable: false })).toBe("Server not reachable");
  expect(text({ listening: false })).toBe("Port not available");
  expect(text({ route: { ...live.route, state: "closed" } })).toBe("Closed");
  expect(text({ active: 2, route: { ...live.route, state: "closed" } })).toBe(
    "Closing, 2 left",
  );
  expect(text({ pool: { problem: "x" } as EndpointStatus["pool"] })).toBe(
    "Open, but the pool does not work",
  );
  expect(text({}, { ...endpoint, epoch: 3 })).toBe("Waiting for the gateway");
  expect(text({}, { ...endpoint, problem: "x" })).toBe(
    "Does not follow its route",
  );
  expect(endpointState(endpoint, view()).text).toBe("Waiting for the gateway");
  expect(endpointState(endpoint, { ...view(), status: null }).state).toBe(
    "unknown",
  );
});

test("endpoints without a record are listed, removed ones are not", () => {
  const removed = {
    ...live,
    route: { ...live.route, id: "b", state: "removed" as const },
  };
  expect(strays([], view(live, removed))).toEqual([live]);
  expect(strays([{ id: "a" }], view(live, removed))).toEqual([]);
});

test("the configured name comes before the listen address", () => {
  expect(gatewayHost(view())).toBe("127.0.0.1");
  expect(gatewayHost({ ...view(), host: "db.example.com" })).toBe(
    "db.example.com",
  );
});

test("ports of endpoints and of pools are taken", () => {
  const endpoints = [
    { port: 6432, settings: { pool: { listen: 6434 } } },
    { port: 6435, settings: {} },
  ] as Endpoint[];
  expect(freePorts("6432-6436", endpoints)).toEqual([6433, 6436]);
  expect(freePorts("", [])).toEqual([]);
});
