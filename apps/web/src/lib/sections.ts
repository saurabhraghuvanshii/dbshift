export type Section = {
  slug: string;
  title: string;
  /** What the page will do, and the roadmap phase that first delivers it. */
  summary: string;
  phase: number;
};

/** Sidebar pages that are not built yet. Overview is a real page at "/". */
export const sections: readonly Section[] = [
  {
    slug: "connections",
    title: "Connections",
    summary: "Register source and target databases and see what they support.",
    phase: 2,
  },
  {
    slug: "migrations",
    title: "Migrations",
    summary: "Plan, approve and follow migrations.",
    phase: 4,
  },
  {
    slug: "gateway",
    title: "Gateway",
    summary: "Manage database endpoints and the routes behind them.",
    phase: 8,
  },
  {
    slug: "replication",
    title: "Replication",
    summary: "Follow replication progress, lag and retained WAL.",
    phase: 5,
  },
  {
    slug: "cdc",
    title: "CDC",
    summary: "Follow change data capture connectors and offsets.",
    phase: 14,
  },
  {
    slug: "dependencies",
    title: "Dependencies",
    summary: "See which applications use each database.",
    phase: 10,
  },
  {
    slug: "experiments",
    title: "Experiments",
    summary: "Run repeatable fault scenarios against lab databases.",
    phase: 15,
  },
  {
    slug: "observability",
    title: "Observability",
    summary: "View measured latency, throughput and interruption.",
    phase: 16,
  },
  {
    slug: "advisor",
    title: "AI Advisor",
    summary: "Read evidence-backed migration risks and recommendations.",
    phase: 18,
  },
  {
    slug: "audit",
    title: "Audit",
    summary: "Review who did what, when and why.",
    phase: 2,
  },
  {
    slug: "settings",
    title: "Settings",
    summary: "Manage sign-in, roles and API tokens.",
    phase: 2,
  },
];
