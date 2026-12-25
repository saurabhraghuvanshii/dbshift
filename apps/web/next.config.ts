import path from "node:path";
import type { NextConfig } from "next";

const config: NextConfig = {
  poweredByHeader: false,
  // The repository has its own AGENTS.md, so stop `next dev` from writing one.
  agentRules: false,
  experimental: { agentUpgrade: false },
  turbopack: { root: path.join(import.meta.dirname, "../..") },
  headers: async () => [
    {
      source: "/:path*",
      headers: [
        { key: "X-Content-Type-Options", value: "nosniff" },
        { key: "Referrer-Policy", value: "same-origin" },
      ],
    },
  ],
};

export default config;
