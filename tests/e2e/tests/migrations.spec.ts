import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import { running, setting, signIn } from "./helpers.ts";

const lab = {
  database: "postgres",
  username: "dbshift",
  password: setting("DBSHIFT_LAB_POSTGRES_PASSWORD"),
  tls_mode: "verify-full",
  ca_cert: readFileSync(`${setting("DBSHIFT_LAB_TLS_DIR")}/ca.crt`, "utf8"),
};

test("a plan is blocked until its problems are gone", async ({ page }) => {
  const source = setting("DBSHIFT_TEST_SOURCE");
  execFileSync(
    "psql",
    [
      "--no-psqlrc",
      "--quiet",
      `--file=../fixtures/source.sql`,
      `host=${source.split(":")[0]} port=${source.split(":")[1]} user=postgres dbname=postgres sslmode=require`,
    ],
    { env: { ...process.env, PGPASSWORD: lab.password } },
  );

  await signIn(page, "admin");
  await page.goto(`${running}/migrations/new`);
  await expect(page.getByText("A plan needs one source")).toBeVisible();

  for (const [purpose, address] of [
    ["source", source],
    ["target", setting("DBSHIFT_TEST_TARGET")],
  ] as const) {
    const [host, port] = address.split(":");
    const created = await page.request.post(`${running}/v1/connections`, {
      data: {
        ...lab,
        name: `lab ${purpose}`,
        purpose,
        host,
        port: Number(port),
      },
    });
    expect(created.status()).toBe(201);
  }

  const plan = async (name: string, database: string) => {
    await page.goto(`${running}/migrations/new`);
    await page.getByLabel("Name").fill(name);
    await page.getByRole("radio", { name: /Logical/ }).check();
    await page.getByRole("checkbox", { name: database }).check();
    await page.getByRole("button", { name: "Create plan" }).click();
    await expect(page.getByRole("heading", { name })).toBeVisible();
    await expect(page.getByRole("status")).toContainText("Not checked");
    await page.getByRole("button", { name: "Run checks" }).click();
  };

  await plan("Bad plan", "fixture_incompatible");
  await expect(page.getByRole("status")).toContainText("Blocked");
  await expect(
    page.getByText("Tables without a replica identity in fixture_incompatible"),
  ).toBeVisible();
  await expect(page.getByText("public.no_key")).toBeVisible();

  await plan("Good plan", "fixture_ready");
  await expect(page.getByRole("status")).toContainText("Compatible");
  await expect(page.getByText("not approval to cut over")).toBeVisible();

  await page.goto(`${running}/migrations`);
  await expect(page.getByRole("row", { name: /Bad plan/ })).toContainText(
    "Blocked",
  );
  await expect(page.getByRole("row", { name: /Good plan/ })).toContainText(
    "Compatible",
  );
});
