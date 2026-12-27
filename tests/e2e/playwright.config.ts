import { defineConfig, devices } from "@playwright/test";

// Run through scripts/test-e2e.sh, which starts the databases and the identity
// provider and passes their settings to the servers below.
if (!process.env.DBSHIFT_METADATA_URL)
  throw new Error("Run scripts/test-e2e.sh");

const root = "../..";
const web = `${root}/apps/web`;
const next = "node_modules/.bin/next start --hostname 127.0.0.1 --port";

export default defineConfig({
  testDir: "tests",
  forbidOnly: true,
  workers: 1, // tests share one database
  reporter: "list",
  use: { ...devices["Desktop Chrome"], trace: "retain-on-failure" },
  webServer: [
    {
      command: "bin/control-plane serve",
      cwd: root,
      url: "http://127.0.0.1:18080/readyz",
      env: {
        DBSHIFT_CONTROL_PLANE_ADDR: "127.0.0.1:18080",
        DBSHIFT_GATEWAY_ADMIN_URL: "http://127.0.0.1:18081",
      },
    },
    {
      command: "bin/gateway",
      cwd: root,
      url: "http://127.0.0.1:18081/healthz",
      env: { DBSHIFT_GATEWAY_ADMIN_ADDR: "127.0.0.1:18081" },
    },
    {
      command: `${next} 13000`,
      cwd: web,
      url: "http://127.0.0.1:13000",
      env: {
        DBSHIFT_CONTROL_PLANE_URL: "http://127.0.0.1:18080",
        DBSHIFT_GATEWAY_ADMIN_URL: "http://127.0.0.1:18081",
      },
    },
    {
      // A console whose services are all down: nothing listens on port 1.
      command: `${next} 13001`,
      cwd: web,
      url: "http://127.0.0.1:13001",
      env: {
        DBSHIFT_CONTROL_PLANE_URL: "http://127.0.0.1:1",
        DBSHIFT_GATEWAY_ADMIN_URL: "http://127.0.0.1:1",
      },
    },
  ],
});
