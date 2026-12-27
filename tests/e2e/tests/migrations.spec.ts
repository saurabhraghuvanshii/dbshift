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

/** Runs SQL on the lab source as its superuser. */
function onSource(database: string, sql: string) {
  const [host, port] = setting("DBSHIFT_TEST_SOURCE").split(":");
  execFileSync(
    "psql",
    [
      "--no-psqlrc",
      "--quiet",
      "--output=/dev/null",
      `--command=${sql}`,
      `host=${host} port=${port} user=postgres dbname=${database} sslmode=require`,
    ],
    { env: { ...process.env, PGPASSWORD: lab.password } },
  );
}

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

test("a live migration replicates until it is aborted", async ({ page }) => {
  test.setTimeout(180_000);
  await signIn(page, "admin");
  // Remove what the other tests made, so that the target can get an agent.
  const get = async (path: string) =>
    (await page.request.get(`${running}/v1/${path}`)).json();
  for (const { id } of (await get("migrations")).migrations)
    await page.request.delete(`${running}/v1/migrations/${id}`, {
      data: { reason: "Next test" },
    });
  for (const [name, label, address] of [
    ["lab source", "Replication address", "lab-source:5432"],
    ["lab target", "Agent address", setting("DBSHIFT_TEST_AGENT")],
  ]) {
    await page.goto(`${running}/connections`);
    await page.getByRole("link", { name }).click();
    await page.getByRole("link", { name: "Edit" }).click();
    await page.getByLabel(label!).fill(address!);
    await page.getByLabel("Password").fill(lab.password);
    await page.getByRole("button", { name: "Test and save" }).click();
    await expect(page.getByText(address!)).toBeVisible();
  }

  await page.goto(`${running}/migrations/new`);
  await page.getByLabel("Name").fill("Whole server");
  await page.getByRole("radio", { name: /Physical/ }).check();
  await page.getByRole("button", { name: "Create plan" }).click();
  await page.getByRole("button", { name: "Start migration" }).click();
  await confirm(page, "Move to new hardware", "Start");
  await page.getByRole("button", { name: "Approve" }).click();
  await expect(page.getByRole("dialog")).toContainText("will be replaced");
  await confirm(page, "The target is empty", "Approve");

  const run = page.getByRole("status", { name: "Run" });
  await expect(run).toContainText("Ready", { timeout: 90_000 });
  await expect(page.getByRole("status", { name: "Replication" })).toContainText(
    "Streaming",
    { timeout: 15_000 },
  );
  await expect(page.getByText("cannot cut over yet")).toBeVisible();
  await expect(page.getByRole("button", { name: "Approve" })).toHaveCount(0);

  await page
    .getByRole("navigation", { name: "Main" })
    .getByRole("link", { name: "Replication" })
    .click();
  await expect(page.getByRole("row", { name: /Whole server/ })).toContainText(
    "Streaming",
  );

  // A slot that nobody reads, which the last test looks for.
  onSource(
    "postgres",
    "SELECT pg_create_physical_replication_slot('forgotten', true)",
  );

  // The source's page tells what it keeps from what the target lacks.
  await page.getByRole("link", { name: "lab source" }).click();
  await expect(
    page.getByRole("row", { name: /^dbshift_/ }).first(),
  ).toContainText("Whole server, in progress", { timeout: 30_000 });
  await expect(
    page.getByRole("table", { name: "Readers" }).getByRole("row").nth(1),
  ).toContainText("streaming");
  await expect(page.getByRole("img", { name: /^Lag:/ })).toBeVisible();

  await page.getByRole("link", { name: "Whole server" }).click();
  await page.getByRole("button", { name: "Abort" }).click();
  await expect(page.getByRole("dialog")).toContainText("original data back");
  await confirm(page, "Only a test", "Abort run");
  await expect(run).toContainText("Aborted", { timeout: 60_000 });
  await page.goto(`${running}/replication`);
  await expect(page.getByText("No live migration")).toBeVisible();
});

test("a live logical migration copies one database", async ({ page }) => {
  test.setTimeout(180_000);
  await signIn(page, "admin");
  await page.goto(`${running}/migrations/new`);
  await page.getByLabel("Name").fill("One database");
  await page.getByRole("radio", { name: /Logical/ }).check();
  await page.getByRole("checkbox", { name: "fixture_ready" }).check();
  await page.getByRole("button", { name: "Create plan" }).click();
  await page.getByRole("button", { name: "Start migration" }).click();
  await expect(page.getByRole("dialog")).toContainText(
    "creates fixture_ready on lab target",
  );
  await confirm(page, "Move one database", "Start");
  await page.getByRole("button", { name: "Approve" }).click();
  await expect(page.getByRole("dialog")).toContainText(
    "do not change the source's schema",
  );
  await confirm(page, "The database is new there", "Approve");

  const run = page.getByRole("status", { name: "Run" });
  await expect(run).toContainText("Ready", { timeout: 90_000 });
  const replication = page.getByRole("status", {
    name: "Replication of fixture_ready",
  });
  await expect(replication).toContainText("Streaming", { timeout: 15_000 });
  await expect(page.getByText("cannot cut over yet")).toBeVisible();
  await expect(page.getByRole("button", { name: "Approve" })).toHaveCount(0);

  await page.goto(`${running}/replication`);
  await expect(page.getByRole("row", { name: /One database/ })).toContainText(
    "Streaming",
  );
  await page.getByRole("link", { name: "One database" }).click();

  // The console says so when the schema changes, and the run stops.
  onSource(
    "fixture_ready",
    "CREATE TABLE public.added_later (id int PRIMARY KEY)",
  );
  await expect(run).toContainText("Needs intervention", { timeout: 40_000 });
  await expect(page.getByText(/added_later/).first()).toBeVisible();

  await page.getByRole("button", { name: "Abort" }).click();
  await expect(page.getByRole("dialog")).toContainText("drops the databases");
  await confirm(page, "Only a test", "Abort run");
  await expect(run).toContainText("Aborted", { timeout: 60_000 });
});

test("a forgotten slot raises an alert and stays", async ({ page }) => {
  test.setTimeout(150_000);
  await signIn(page, "admin");
  const alerts = page
    .getByRole("banner")
    .getByRole("link", { name: /warning/ });
  await expect(alerts).toBeVisible({ timeout: 100_000 });
  await alerts.click();
  await expect(
    page.getByRole("list", { name: "Alerts" }).getByText(/slot forgotten/),
  ).toContainText("never deletes");
  await page
    .getByRole("table", { name: "Servers" })
    .getByRole("link", { name: "lab source" })
    .click();
  const slot = page.getByRole("row", { name: /^forgotten/ });
  await expect(slot).toContainText("Not in use");
  await expect(slot).toContainText("No migration DBShift knows");
  if (process.env.DBSHIFT_SCREENSHOTS)
    await page.screenshot({
      path: `${process.env.DBSHIFT_SCREENSHOTS}/server.png`,
      fullPage: true,
    });

  await page.getByRole("button", { name: "Change limits" }).click();
  await page.getByLabel("Lag of a reader (MiB)").fill("64");
  await confirm(page, "Small lab", "Save limits");
  await expect(page.getByText("64.0 MiB of lag")).toBeVisible();

  onSource("postgres", "SELECT pg_drop_replication_slot('forgotten')");
  await expect(
    page
      .getByRole("list", { name: "Resolved alerts" })
      .getByText(/slot forgotten/),
  ).toBeVisible({ timeout: 45_000 });
});
