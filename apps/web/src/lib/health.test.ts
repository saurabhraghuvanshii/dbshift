import { afterEach, describe, expect, test, vi } from "vitest";
import { checkComponents, worstState } from "./health";

const ready = {
  status: "ready",
  service: "control-plane",
  checks: [{ name: "metadata_database", status: "pass" }],
};
const gateway = {
  status: "not_ready",
  service: "gateway",
  checks: [{ name: "routes", status: "fail", detail: "no routes" }],
};

function respond(controlPlane: unknown, gatewayBody: unknown) {
  vi.stubGlobal("fetch", async (url: URL) => {
    const body = url.port === "1" ? controlPlane : gatewayBody;
    if (body === undefined) throw new TypeError("fetch failed");
    return Response.json(body);
  });
  return checkComponents("http://127.0.0.1:1", "http://127.0.0.1:2");
}

const states = (components: { state: string }[]) =>
  components.map(({ state }) => state);

afterEach(() => vi.unstubAllGlobals());

describe("checkComponents", () => {
  test("a gateway without routes needs attention, not an alarm", async () => {
    const components = await respond(ready, gateway);
    expect(states(components)).toEqual(["ok", "ok", "attention"]);
    expect(components[2]?.detail).toBe("no routes");
  });

  test("shows why the database check failed", async () => {
    const failing = {
      ...ready,
      status: "not_ready",
      checks: [
        { name: "metadata_database", status: "fail", detail: "not migrated" },
      ],
    };
    const components = await respond(failing, gateway);
    expect(components[1]).toMatchObject({
      state: "down",
      detail: "not migrated",
    });
  });

  test("never guesses the database state when the control plane is down", async () => {
    const components = await respond(undefined, undefined);
    expect(states(components)).toEqual(["down", "unknown", "down"]);
  });

  test("rejects a response from some other service", async () => {
    expect(states(await respond({ hello: 1 }, ready))).toEqual([
      "down",
      "unknown",
      "down",
    ]);
  });
});

test("worstState ranks down above everything else", () => {
  const of = (...list: ("ok" | "attention" | "down" | "unknown")[]) =>
    worstState(list.map((state) => ({ name: "", detail: "", state })));
  expect(of("ok", "ok")).toBe("ok");
  expect(of("ok", "attention")).toBe("attention");
  expect(of("unknown", "attention")).toBe("unknown");
  expect(of("down", "unknown")).toBe("down");
});
