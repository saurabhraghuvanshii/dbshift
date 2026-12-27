import { formatTime } from "./format";
import type { Consumer, Coverage, Seen, ServerUse } from "./types";

export const seenLabels: Record<Seen, string> = {
  connected: "Connected",
  recent: "Seen",
  stale: "Stale",
  never: "Never seen",
};

/** What to call a client nobody has declared. */
export function consumerName(consumer: Consumer): string {
  return (
    consumer.application ||
    consumer.role ||
    consumer.address ||
    "A client without a name"
  );
}

export function consumerPath({ via, endpoint_name }: Consumer): string {
  if (via === "gateway") return endpoint_name;
  if (via === "pool") return `${endpoint_name} (pool)`;
  return via === "direct" ? "Direct" : "Unclear";
}

export function consumerAddress({ via, address }: Consumer): string {
  if (address) return address;
  return via === "direct" ? "The server itself" : "Not visible";
}

const order: Seen[] = ["never", "stale", "recent", "connected"];
const later = (a: Seen, b: Seen) =>
  order.indexOf(a) > order.indexOf(b) ? a : b;

export type GraphNode = {
  key: string;
  label: string;
  state: Seen;
  declared: boolean;
};
export type GraphEdge = { from: string; to: string; state: Seen };
export type Graph = {
  applications: GraphNode[];
  paths: string[];
  edges: GraphEdge[];
  /** Applications that did not fit. */
  hidden: number;
};

/**
 * Who reaches a server, and which way. Clients that fit a declared application
 * are drawn as that. The others are drawn by the name they give themselves.
 */
export function dependencyGraph(use: ServerUse, limit = 24): Graph {
  const nodes = new Map<string, GraphNode>();
  const edges = new Map<string, GraphEdge>();
  for (const { id, name, state } of use.dependencies)
    nodes.set(id, { key: id, label: name, state, declared: true });
  for (const consumer of use.consumers) {
    const path = consumerPath(consumer);
    const name = consumerName(consumer);
    const keys = consumer.declared.length
      ? consumer.declared
      : [`seen:${name}`];
    for (const key of keys) {
      const node = nodes.get(key);
      nodes.set(key, {
        key,
        label: node?.label ?? name,
        state: later(node?.state ?? "stale", consumer.state),
        declared: node?.declared ?? false,
      });
      const edge = edges.get(`${key} ${path}`);
      edges.set(`${key} ${path}`, {
        from: key,
        to: path,
        state: later(edge?.state ?? "stale", consumer.state),
      });
    }
  }
  // Those in use first, so that the least important are left out.
  const applications = [...nodes.values()]
    .sort(
      (a, b) =>
        order.indexOf(b.state) - order.indexOf(a.state) ||
        a.label.localeCompare(b.label),
    )
    .slice(0, limit);
  const shown = new Set(applications.map(({ key }) => key));
  const drawn = [...edges.values()].filter(({ from }) => shown.has(from));
  return {
    applications,
    paths: [...new Set(drawn.map(({ to }) => to))].sort(),
    edges: drawn,
    hidden: nodes.size - applications.length,
  };
}

/** What the page does not know, in sentences. */
export function coverageLimits(
  coverage: Coverage,
  problem: string,
  now: Date,
): string[] {
  const limits: string[] = [];
  const minutes = Math.round(coverage.unwatched_seconds / 60);
  if (now.getTime() - Date.parse(coverage.sampled_at) > 60_000)
    limits.push(
      `The latest sample is from ${formatTime(coverage.sampled_at)}. ${problem}`.trim(),
    );
  if (minutes > 0)
    limits.push(
      `DBShift was not watching for ${minutes} ${minutes === 1 ? "minute" : "minutes"} since it began.`,
    );
  if (!coverage.full_view)
    limits.push(
      "The connection's role may not see where others connect from. Grant it pg_monitor.",
    );
  const missed = coverage.opened - coverage.seen;
  if (coverage.full_view && missed > 0)
    limits.push(
      `About ${missed} of ${coverage.opened} sessions ended before a sample could show them. Some may be of DBShift itself.`,
    );
  if (coverage.gateway_problem) limits.push(coverage.gateway_problem);
  if (coverage.overflow_at)
    limits.push(
      `There were more than 1,000 kinds of clients. New ones were left out, last at ${formatTime(coverage.overflow_at)}.`,
    );
  return limits;
}

/** What moving a server means for those who use it. Stale clients count too. */
export function impact(use: ServerUse, databases: string[] | null) {
  const affected = use.consumers.filter(
    ({ database }) =>
      !databases || database === "" || databases.includes(database),
  );
  const names = (via: Consumer["via"][]) => [
    ...new Set(
      affected
        .filter((consumer) => via.includes(consumer.via))
        .map(consumerName),
    ),
  ];
  return {
    direct: names(["direct"]),
    unclear: names(["unclear"]),
    follows: names(["gateway", "pool"]),
    undeclared: [
      ...new Set(
        affected
          .filter(({ declared }) => declared.length === 0)
          .map(consumerName),
      ),
    ],
  };
}
