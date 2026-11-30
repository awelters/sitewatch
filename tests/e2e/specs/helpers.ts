import { expect, type Page } from "@playwright/test";
import { execFileSync } from "node:child_process";
import { resolve } from "node:path";

export const backend = process.env.E2E_BACKEND ?? "python";

// Names must be unique per run: the database volume is preserved between runs.
export function uniqueName(label: string): string {
  return `${label} ${Date.now().toString(36)}${Math.floor(Math.random() * 1e4)}`;
}

// Creates a bounding-box site with the form's example coordinates and returns its page URL path.
export async function createSite(page: Page, name: string): Promise<string> {
  await page.goto("/sites/new");
  await page.getByRole("button", { name: "Fill in example" }).click(); // replaces the name too
  await page.getByLabel(/^Name/).fill(name);
  await page.getByRole("button", { name: "Save site" }).click();
  await expect(page).toHaveURL(/\/sites\/[0-9a-f-]{36}/);
  return new URL(page.url()).pathname;
}

// Runs a Compose command against the single active backend's worker. The service name is derived
// from E2E_BACKEND; the compose file lives at the repository root.
export function composeWorker(action: "stop" | "start"): void {
  const root = resolve(import.meta.dirname, "..", "..", "..");
  execFileSync(
    "docker",
    ["compose", "--project-directory", root, "--profile", backend, action, `worker-${backend}`],
    { stdio: "pipe", env: { ...process.env, SITEWATCH_BACKEND: backend } },
  );
}

// Searches the default range, picks the before/after scenes and starts a comparison.
export async function startComparison(page: Page, before: string, after: string): Promise<void> {
  await page.getByRole("button", { name: "Search scenes" }).click();
  await expect(page.getByTestId("scene-table")).toBeVisible();
  await page.getByRole("button", { name: new RegExp(`${before}.*as before`) }).click();
  await page.getByRole("button", { name: new RegExp(`${after}.*as after`) }).click();
  await page.getByRole("button", { name: "Start comparison" }).click();
}
