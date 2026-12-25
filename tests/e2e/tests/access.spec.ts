import { readFileSync } from "node:fs";
import { expect, type Page, test } from "@playwright/test";
import { running, setting, signIn } from "./helpers.ts";

const ca = readFileSync(`${setting("DBSHIFT_LAB_TLS_DIR")}/ca.crt`, "utf8");

async function fillConnection(page: Page, name: string, password: string) {
  const [host = "", port = ""] = setting("DBSHIFT_TEST_SOURCE").split(":");
  await page.getByLabel("Name", { exact: true }).fill(name);
  await page.getByLabel("Host").fill(host);
  await page.getByLabel("Port").fill(port);
  await page.getByLabel("Username").fill("dbshift");
  await page.getByLabel("Password").fill(password);
  await page.getByLabel("CA certificate").fill(ca);
}

test("connections can be added, checked and deleted", async ({ page }) => {
  await signIn(page, "admin");
  await page.goto(`${running}/connections`);
  await page.getByRole("link", { name: "Add connection" }).click();

  await fillConnection(page, "Orders", "wrong");
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(page.getByRole("alert").first()).toContainText(
    "rejected the username or password",
  );

  // The form keeps what was typed.
  await page
    .getByLabel("Password")
    .fill(setting("DBSHIFT_LAB_POSTGRES_PASSWORD"));
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(page.getByRole("heading", { name: "Orders" })).toBeVisible();
  await expect(page.getByText("On, certificate verified")).toBeVisible();
  await expect(page.getByText("Nothing to report")).toBeVisible();

  await page.getByRole("button", { name: "Check again" }).click();
  await expect(page.getByRole("button", { name: "Check again" })).toBeEnabled();

  await page.getByRole("link", { name: "Edit" }).click();
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Orders");
  await expect(page.getByLabel("Password")).toHaveValue("");
  await page.getByRole("link", { name: "Cancel" }).click();

  await page.getByRole("button", { name: "Delete" }).click();
  await page.getByLabel("Reason").fill("No longer needed");
  await page.getByRole("button", { name: "Delete connection" }).click();
  await expect(page.getByText("No connections yet.")).toBeVisible();

  await page.goto(`${running}/audit`);
  await expect(
    page.getByRole("row", { name: /connection\.delete/ }),
  ).toContainText("No longer needed");
});

test("a new person has no access until an admin gives a role", async ({
  browser,
}) => {
  const viewer = await (await browser.newContext()).newPage();
  await signIn(viewer, "viewer");
  await expect(
    viewer.getByRole("heading", { name: "You do not have access yet" }),
  ).toBeVisible();

  const admin = await (await browser.newContext()).newPage();
  await signIn(admin, "admin");
  await admin.goto(`${running}/settings`);
  await admin
    .getByRole("row", { name: /viewer@lab\.invalid/ })
    .getByRole("button", { name: "Change role" })
    .click();
  const dialog = admin.getByRole("dialog");
  await dialog.getByLabel("Role").selectOption("viewer");
  await dialog.getByLabel("Reason").fill("New team member");
  await dialog.getByRole("button", { name: "Save role" }).click();
  await expect(dialog).toBeHidden();

  await viewer.goto(`${running}/connections`);
  await expect(
    viewer.getByRole("heading", { name: "Connections" }),
  ).toBeVisible();
  await expect(
    viewer.getByRole("link", { name: "Add connection" }),
  ).toHaveCount(0);
  await viewer.goto(`${running}/settings`);
  await expect(viewer.getByText("Your role does not allow")).toBeVisible();
});

test("API tokens are shown once and stop working when revoked", async ({
  page,
  playwright,
}) => {
  await signIn(page, "admin");
  await page.goto(`${running}/settings`);
  await page.getByLabel("Token name").fill("ci");
  await page.getByRole("button", { name: "Create token" }).click();
  const token = await page.getByRole("status").locator("code").innerText();

  const script = await playwright.request.newContext({
    extraHTTPHeaders: { Authorization: `Bearer ${token}` },
  });
  const status = async () =>
    (await script.get(`${running}/v1/connections`)).status();
  expect(await status()).toBe(200);

  await page.reload();
  await expect(page.getByText(token)).toHaveCount(0);
  await page.getByRole("button", { name: "Revoke ci" }).click();
  await page.getByRole("button", { name: "Confirm revoking ci" }).click();
  await expect(page.getByText(/^Revoked /)).toBeVisible();
  expect(await status()).toBe(401);
});

test("signing out ends the session", async ({ page }) => {
  await signIn(page, "admin");
  const cookies = await page.context().cookies();
  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page).toHaveURL(`${running}/sign-in`);
  // Even a copy of the old cookie no longer works.
  await page.context().addCookies(cookies);
  await page.goto(running);
  await expect(page).toHaveURL(`${running}/sign-in`);
});

test("pages run under a strict script policy", async ({ page }) => {
  const problems: string[] = [];
  page.on("console", (message) => {
    if (message.type() === "error") problems.push(message.text());
  });
  await signIn(page, "admin");
  const response = await page.reload();
  const policy = response?.headers()["content-security-policy"] ?? "";
  expect(policy).toContain("'strict-dynamic'");
  expect(policy).not.toContain("unsafe-eval");
  expect(problems).toEqual([]);
});
