import { expect, test } from "@playwright/test";
import { running, servicesDown, signIn } from "./helpers.ts";

test("overview shows the real state of each service", async ({ page }) => {
  await signIn(page, "admin");
  await expect(page.getByRole("row", { name: /Control plane/ })).toContainText(
    "OK",
  );
  await expect(
    page.getByRole("row", { name: /Metadata database/ }),
  ).toContainText("schema is current");
  await expect(page.getByRole("row", { name: /Gateway/ })).toContainText(
    "no routes",
  );
});

test("overview reports services that are down", async ({ page }) => {
  await page.goto(servicesDown);
  await expect(page.getByRole("banner")).toContainText("Down");
  await expect(page.getByRole("row", { name: /Control plane/ })).toContainText(
    "Not responding",
  );
  await expect(
    page.getByRole("row", { name: /Metadata database/ }),
  ).toContainText("Unknown");
});

test("status refreshes without a reload", async ({ page }) => {
  await signIn(page, "admin");
  const checkedAt = page.locator("time");
  const first = await checkedAt.getAttribute("datetime");
  await expect(checkedAt).not.toHaveAttribute("datetime", first ?? "", {
    timeout: 15_000,
  });
});

test("every sidebar page opens and unbuilt ones say so", async ({ page }) => {
  await signIn(page, "admin");
  const links = page.getByRole("navigation", { name: "Main" }).locator("a");
  await expect(links).toHaveCount(12);
  const built = [
    "Connections",
    "Migrations",
    "Gateway",
    "Replication",
    "Dependencies",
    "Audit",
    "Settings",
  ];
  for (const link of (await links.all()).slice(1)) {
    const title = await link.innerText();
    await link.click();
    await expect(
      page.getByRole("heading", { level: 1, name: title }),
    ).toBeVisible();
    await expect(page.getByText("Not built yet")).toHaveCount(
      built.includes(title) ? 0 : 1,
    );
    await expect(link).toHaveAttribute("aria-current", "page");
  }
});

test("unknown pages return 404", async ({ page }) => {
  await signIn(page, "admin");
  const response = await page.goto(`${running}/nope`);
  expect(response?.status()).toBe(404);
  await expect(
    page.getByRole("heading", { name: "Page not found" }),
  ).toBeVisible();
});

test("keyboard users can skip the navigation", async ({ page }) => {
  await signIn(page, "admin");
  await page.keyboard.press("Tab");
  await expect(
    page.getByRole("link", { name: "Skip to content" }),
  ).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.locator("#main")).toBeFocused();
});

test("fits a phone without horizontal scrolling", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 700 });
  await signIn(page, "admin");
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
});
