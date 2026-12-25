import { expect, type Page } from "@playwright/test";

export const running = "http://127.0.0.1:13000";
export const servicesDown = "http://127.0.0.1:13001";

export function setting(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is not set`);
  return value;
}

/** Signs in through the lab identity provider. */
export async function signIn(
  page: Page,
  person: "admin" | "operator" | "approver" | "viewer",
) {
  await page.goto(running);
  await expect(page).toHaveURL(`${running}/sign-in`);
  await page.getByRole("link", { name: "Sign in" }).click();
  await page.locator('input[name="login"]').fill(`${person}@lab.invalid`);
  await page
    .locator('input[name="password"]')
    .fill(setting("DBSHIFT_LAB_USER_PASSWORD"));
  await page.locator('button[type="submit"]').click();
  await expect(page).toHaveURL(`${running}/`);
}
