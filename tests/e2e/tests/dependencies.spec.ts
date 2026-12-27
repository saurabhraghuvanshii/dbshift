import { spawn } from "node:child_process";
import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import { running, setting, signIn } from "./helpers.ts";

const password = setting("DBSHIFT_LAB_POSTGRES_PASSWORD");
const [host = "", port = ""] = setting("DBSHIFT_TEST_SOURCE").split(":");

/** An application that stays connected until it is killed. */
function application(name: string) {
  return spawn(
    "psql",
    [
      "--no-psqlrc",
      "--command=SELECT pg_sleep(300)",
      `host=${host} port=${port} user=dbshift dbname=postgres sslmode=require application_name=${name}`,
    ],
    { env: { ...process.env, PGPASSWORD: password }, stdio: "ignore" },
  );
}

test("applications are seen, declared and shown in a plan", async ({
  page,
}) => {
  test.setTimeout(120_000); // a server is sampled every 15 seconds
  await signIn(page, "admin");
  const connections = await Promise.all(
    [
      { name: "Used by applications", purpose: "source", port: Number(port) },
      {
        name: "Not used yet",
        purpose: "target",
        port: Number(setting("DBSHIFT_TEST_TARGET").split(":")[1]),
      },
    ].map(async (changes) => {
      const made = await page.request.post(`${running}/v1/connections`, {
        data: {
          host,
          database: "postgres",
          username: "dbshift",
          password,
          tls_mode: "verify-full",
          ca_cert: readFileSync(
            `${setting("DBSHIFT_LAB_TLS_DIR")}/ca.crt`,
            "utf8",
          ),
          ...changes,
        },
      });
      expect(made.status()).toBe(201);
      return ((await made.json()) as { id: string }).id;
    }),
  );
  const applications = [application("shop-web"), application("nightly")];
  try {
    await page.goto(`${running}/dependencies`);
    await page.getByRole("link", { name: "Used by applications" }).click();
    const seen = page.getByRole("table", { name: "Seen" });
    for (const name of ["shop-web", "nightly"])
      await expect(seen.getByRole("row", { name })).toContainText(
        "Undeclared",
        { timeout: 40_000 },
      );
    await expect(seen.getByRole("row", { name: "shop-web" })).toContainText(
      "Connected, 1",
    );

    await page.getByRole("link", { name: "Declare an application" }).click();
    await page.getByLabel("Name", { exact: true }).fill("Shop");
    await page.getByLabel("Owner").fill("Shop team");
    await page.getByLabel("Reason").fill("Before the migration");
    await page.getByRole("button", { name: "Declare" }).click();
    await expect(page.getByRole("alert").first()).toContainText(
      "so that DBShift can recognize it",
    );
    await page.getByLabel("Application name").fill("shop-web");
    await page.getByRole("button", { name: "Declare" }).click();
    const declared = page.getByRole("table", { name: "Declared" });
    await expect(
      declared.getByRole("row", { name: /Shop team/ }),
    ).toContainText("Connected");
    await expect(seen.getByRole("row", { name: "shop-web" })).not.toContainText(
      "Undeclared",
    );
    await expect(
      page.getByRole("img", { name: /Who uses Used by applications/ }),
    ).toBeVisible();

    const plan = await page.request.post(`${running}/v1/migrations`, {
      data: {
        name: "With applications",
        strategy: "physical",
        source_id: connections[0],
        target_id: connections[1],
        databases: [],
      },
    });
    expect(plan.status()).toBe(201);
    const { id } = (await plan.json()) as { id: string };
    await page.goto(`${running}/migrations/${id}`);
    await expect(page.getByText(/^Undeclared \(\d+\)$/)).toBeVisible();
    await expect(page.getByText(/nightly/).first()).toBeVisible();

    await page.goto(`${running}/dependencies/${connections[0]}`);
    await declared.getByRole("button", { name: "Remove" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("Reason").fill("Clean up");
    await dialog.getByRole("button", { name: "Remove application" }).click();
    await expect(page.getByText("Nothing declared.")).toBeVisible();
    for (const path of [
      `migrations/${id}`,
      ...connections.map((connection) => `connections/${connection}`),
    ]) {
      const removed = await page.request.delete(`${running}/v1/${path}`, {
        data: { reason: "Clean up" },
      });
      expect(removed.status()).toBe(204);
    }
  } finally {
    for (const one of applications) one.kill();
  }
});
