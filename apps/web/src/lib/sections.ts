export type Section = {
  slug: string;
  title: string;
  /** Set while the page is not built: what it will do, and in which phase. */
  planned?: { summary: string; phase: number };
};

/** The sidebar, in order. Overview comes first, at "/". */
export const sections: readonly Section[] = [
  {
    slug: "connections",
    title: "Connections",
  },
  {
    slug: "migrations",
    title: "Migrations",
    planned: { summary: "Plan, approve and follow migrations.", phase: 4 },
  },
  {
    slug: "gateway",
    title: "Gateway",
    planned: {
      summary: "Manage database endpoints and the routes behind them.",
      phase: 8,
    },
  },
  {
    slug: "replication",
    title: "Replication",
    planned: {
      summary: "Follow replication progress, lag and retained WAL.",
      phase: 5,
    },
  },
  {
    slug: "cdc",
    title: "CDC",
    planned: {
      summary: "Follow change data capture connectors and offsets.",
      phase: 14,
    },
  },
  {
    slug: "dependencies",
    title: "Dependencies",
    planned: {
      summary: "See which applications use each database.",
      phase: 10,
    },
  },
  {
    slug: "experiments",
    title: "Experiments",
    planned: {
      summary: "Run repeatable fault scenarios against lab databases.",
      phase: 15,
    },
  },
  {
    slug: "observability",
    title: "Observability",
    planned: {
      summary: "View measured latency, throughput and interruption.",
      phase: 16,
    },
  },
  {
    slug: "advisor",
    title: "AI Advisor",
    planned: {
      summary: "Read evidence-backed migration risks and recommendations.",
      phase: 18,
    },
  },
  {
    slug: "audit",
    title: "Audit",
  },
  {
    slug: "settings",
    title: "Settings",
  },
];
