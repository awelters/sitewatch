import { expect, test } from "@playwright/test";
import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { createSite, startComparison, uniqueName } from "./helpers";

// Not a regression test: captures the demo screens from a running stack. Skipped unless
// E2E_SCREENSHOTS names an output directory. Every image shown is a synthetic fixture.
const outDir = process.env.E2E_SCREENSHOTS;

test.skip(!outDir, "set E2E_SCREENSHOTS=<directory> to capture screenshots");

test("capture the demo screens", async ({ page }) => {
  const dir = resolve(outDir!);
  mkdirSync(dir, { recursive: true });
  await page.setViewportSize({ width: 1280, height: 900 });

  await createSite(page, uniqueName("Demo site"));
  await page.getByRole("button", { name: "Search scenes" }).click();
  await expect(page.getByTestId("scene-table")).toBeVisible();
  await page.screenshot({ path: resolve(dir, "01-site-and-scenes.png"), fullPage: true });

  await startComparison(page, "synthetic-scene-0001", "synthetic-scene-0005");
  await expect(page.getByTestId("job-state")).toHaveAttribute("data-job-state", "succeeded");
  await expect(page.getByTestId("image-panel-after")).toBeVisible();
  await page.getByLabel("Change observed").check();
  await page.getByLabel("Note (optional)").fill("New structure visible in the north-east corner.");
  await page.getByRole("button", { name: "Add review" }).click();
  await expect(page.getByTestId("review-item").first()).toBeVisible();
  await page.screenshot({ path: resolve(dir, "02-comparison-and-review.png"), fullPage: true });

  await createSite(page, "fake-outcome:processing-failed");
  await startComparison(page, "synthetic-scene-0001", "synthetic-scene-0005");
  await expect(page.getByTestId("job-failure")).toBeVisible();
  await page.screenshot({ path: resolve(dir, "03-failed-job.png"), fullPage: true });

  await createSite(page, "fake-outcome:rate-limited");
  await page.getByRole("button", { name: "Search scenes" }).click();
  await expect(page.getByTestId("error-state")).toHaveAttribute("data-error-category", "rate_limited");
  await page.screenshot({ path: resolve(dir, "04-provider-rate-limited.png"), fullPage: true });
});
