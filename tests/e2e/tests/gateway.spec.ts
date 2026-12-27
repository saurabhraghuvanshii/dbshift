import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { expect, type Page, test } from "@playwright/test";
import { running, setting, signIn } from "./helpers.ts";

const password = setting("DBSHIFT_LAB_POSTGRES_PASSWORD");
const port = setting("DBSHIFT_GATEWAY_PORTS").split("-")[0];

/** Asks the database behind the endpoint, as an application would. */
function query(): string {
  return execFileSync(
    "psql",
    [
      "--no-psqlrc",
      "-tA",
      "--command=SELECT 42",
      `host=127.0.0.1 port=${port} user=dbshift dbname=postgres sslmode=verify-full sslrootcert=${setting("DBSHIFT_LAB_TLS_DIR")}/ca.crt`,
    ],
    {
      env: { ...process.env, PGPASSWORD: password },
      encoding: "utf8",
      stdio: "pipe",
    },
  ).trim();
}

async function confirm(page: Page, reason: string, button: string) {
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Reason").fill(reason);
  await dialog.getByRole("button", { name: button, exact: true }).click();
}

test("an endpoint is added, closed, opened and removed", async ({ page }) => {
  await signIn(page, "admin");
  await page.goto(`${running}/gateway/new`);
  await expect(page.getByText("An endpoint leads to a source")).toBeVisible();

  const [host, sourcePort] = setting("DBSHIFT_TEST_SOURCE").split(":");
  const created = await page.request.post(`${running}/v1/connections`, {
    data: {
      name: "Behind the gateway",
      purpose: "source",
      host,
      port: Number(sourcePort),
      database: "postgres",
      username: "dbshift",
      password,
      tls_mode: "verify-full",
      ca_cert: readFileSync(`${setting("DBSHIFT_LAB_TLS_DIR")}/ca.crt`, "utf8"),
    },
  });
  expect(created.status()).toBe(201);
  const { id } = (await created.json()) as { id: string };

  await page.goto(`${running}/gateway`);
  await expect(page.getByText("No endpoints yet.")).toBeVisible();
  await page.getByRole("link", { name: "Add endpoint" }).click();
  await page.getByLabel("Name").fill("Shop");
  await page.getByLabel("Database").selectOption("postgres");
  await page.getByLabel("Reason").fill("First endpoint");
  await page.getByRole("button", { name: "Add endpoint" }).click();
  await expect(page.getByRole("heading", { name: "Shop" })).toBeVisible();
  const state = page.getByRole("status", { name: "Endpoint" });
  await expect(state).toContainText("Open", { timeout: 15_000 });
  expect(query()).toBe("42");

  await page.getByRole("button", { name: "Close", exact: true }).click();
  await expect(page.getByRole("dialog")).toContainText("rolled back");
  await confirm(page, "Maintenance", "Close endpoint");
  await expect(state).toContainText("Closed");
  expect(query).toThrow();
  await expect(page.getByRole("row", { name: /Maintenance/ })).toContainText(
    "closed",
  );

  await page.getByRole("button", { name: "Open", exact: true }).click();
  await confirm(page, "Done", "Open endpoint");
  await expect(state).toContainText("Open", { timeout: 15_000 });
  expect(query()).toBe("42");

  await page.goto(`${running}/gateway`);
  await expect(page.getByRole("row", { name: /Shop/ })).toContainText(
    `127.0.0.1:${port}`,
  );
  await page.goto(`${running}/`);
  await expect(page.getByRole("row", { name: /Gateway/ })).toContainText("OK");

  await page.goto(`${running}/gateway`);
  await page.getByRole("link", { name: "Shop" }).click();
  await page.getByRole("button", { name: "Remove", exact: true }).click();
  await confirm(page, "Not needed", "Remove endpoint");
  await expect(page.getByText("No endpoints yet.")).toBeVisible();
  expect(query).toThrow();

  const deleted = await page.request.delete(`${running}/v1/connections/${id}`, {
    data: { reason: "Clean up" },
  });
  expect(deleted.status()).toBe(204);
});
