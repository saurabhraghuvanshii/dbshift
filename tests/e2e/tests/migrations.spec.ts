import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { expect, type Page, test } from "@playwright/test";
import { running, setting, signIn } from "./helpers.ts";

const lab = {
  database: "postgres",
  username: "dbshift",
  password: setting("DBSHIFT_LAB_POSTGRES_PASSWORD"),
  tls_mode: "verify-full",
  ca_cert: readFileSync(`${setting("DBSHIFT_LAB_TLS_DIR")}/ca.crt`, "utf8"),
};

/** Fills in the dialog that is open. */
async function confirm(page: Page, reason: string, button: string) {
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Reason").fill(reason);
  await dialog.getByRole("button", { name: button, exact: true }).click();
  await expect(dialog).toBeHidden();
}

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
    await expect(
      page.getByRole("status", { name: "Compatibility" }),
    ).toContainText("Not checked");
    await page.getByRole("button", { name: "Run checks" }).click();
  };

  await plan("Bad plan", "fixture_incompatible");
  await expect(
    page.getByRole("status", { name: "Compatibility" }),
  ).toContainText("Blocked");
  await expect(
    page.getByText("Tables without a replica identity in fixture_incompatible"),
  ).toBeVisible();
  await expect(page.getByText("public.no_key")).toBeVisible();

  await plan("Good plan", "fixture_ready");
  await expect(
    page.getByRole("status", { name: "Compatibility" }),
  ).toContainText("Compatible");
  await expect(page.getByText("not approval to cut over")).toBeVisible();

  await page.goto(`${running}/migrations`);
  await expect(page.getByRole("row", { name: /Bad plan/ })).toContainText(
    "Blocked",
  );
  await expect(page.getByRole("row", { name: /Good plan/ })).toContainText(
    "Compatible",
  );
});

test("a dry run waits for an approver and updates open pages", async ({
  page,
  browser,
}) => {
  await signIn(page, "admin");
  await page.goto(`${running}/migrations`);
  await page.getByRole("link", { name: "Good plan" }).click();
  const run = page.getByRole("status", { name: "Run" });
  await expect(run).toContainText("Not started");

  // An approver watches the same plan from another browser.
  const approver = await (await browser.newContext()).newPage();
  await signIn(approver, "approver");
  await page.goto(`${running}/settings`);
  await page
    .getByRole("row", { name: /approver@lab\.invalid/ })
    .getByRole("button", { name: "Change role" })
    .click();
  await page.getByRole("dialog").getByLabel("Role").selectOption("approver");
  await confirm(page, "Approves migrations", "Save role");
  await approver.goto(`${running}/migrations`);
  await approver.getByRole("link", { name: "Good plan" }).click();
  const seen = approver.getByRole("status", { name: "Run" });
  await expect(seen).toContainText("Not started");
  await expect(
    approver.getByRole("button", { name: "Start dry run" }),
  ).toHaveCount(0);

  await page.goBack();
  await page.getByRole("button", { name: "Start dry run" }).click();
  await confirm(page, "Practice", "Start");
  await expect(run).toContainText("Waiting for approval");

  // Neither page is reloaded. The limit is well below the 10-second refresh,
  // so only the event stream can be on time.
  const live = { timeout: 5_000 };
  await expect(seen).toContainText("Waiting for approval", live);
  await approver.getByRole("button", { name: "Approve" }).click();
  await expect(approver.getByRole("dialog")).toContainText("fixture_ready");
  await expect(approver.getByRole("dialog")).toContainText("dry run");
  await confirm(approver, "Looks right", "Approve");
  await expect(approver.getByText("must agree before writes move")).toBeVisible(
    live,
  );
  await approver.getByRole("button", { name: "Approve" }).click();
  await confirm(approver, "Go", "Approve");
  await expect(run).toContainText("Completed", live);
  await expect(page.getByText("No database was changed")).toBeVisible();
  await expect(
    page.getByRole("list", { name: "Steps" }).getByText("Dry run: skipped"),
  ).toHaveCount(8);

  await page.getByRole("button", { name: "Start dry run" }).click();
  await confirm(page, "Again", "Start");
  await expect(run).toContainText("Waiting for approval", live);
  await page.getByRole("button", { name: "Abort" }).click();
  await confirm(page, "Changed my mind", "Abort run");
  await expect(run).toContainText("Aborted", live);
});
