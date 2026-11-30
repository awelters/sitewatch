import { expect, test } from "@playwright/test";
import { backend, composeWorker, createSite, startComparison, uniqueName } from "./helpers";

test("server-side geometry validation is shown under the geometry field", async ({ page }) => {
  await page.goto("/sites/new");
  await page.getByLabel(/^Name/).fill(uniqueName("E2E bowtie"));
  await page.getByLabel("Paste GeoJSON").check();
  const bowtie = { type: "Polygon", coordinates: [[[0, 0], [1, 1], [1, 0], [0, 1], [0, 0]]] };
  await page.getByRole("textbox", { name: "GeoJSON geometry" }).fill(JSON.stringify(bowtie));
  const posted = page.waitForResponse((r) => r.url().endsWith("/api/sites") && r.request().method() === "POST");
  await page.getByRole("button", { name: "Save site" }).click();
  expect((await posted).status()).toBe(400);
  await expect(page.getByTestId("geometry-errors")).toBeVisible();
});

test("provider denial on search is a visible, categorised error", async ({ page }) => {
  await createSite(page, "fake-outcome:access-denied");
  await page.getByRole("button", { name: "Search scenes" }).click();
  await expect(page.getByTestId("error-state")).toHaveAttribute("data-error-category", "denied");
});

test("a failed render job shows its failure code and offers no review", async ({ page }) => {
  await createSite(page, "fake-outcome:processing-failed");
  await startComparison(page, "synthetic-scene-0001", "synthetic-scene-0005");
  await expect(page.getByTestId("job-state")).toHaveAttribute("data-job-state", "failed");
  await expect(page.getByTestId("job-failure")).toHaveAttribute("data-failure-code", "processing_failed");
  await expect(page.getByRole("button", { name: "Add review" })).toHaveCount(0);
});

test("worker recovery: a queued job survives worker downtime and completes after restart", async ({ page }) => {
  await createSite(page, uniqueName("E2E recovery"));
  composeWorker("stop");
  try {
    await startComparison(page, "synthetic-scene-0001", "synthetic-scene-0005");
    await expect(page.getByTestId("job-state")).toHaveAttribute("data-job-state", "queued");
    // Still queued after several poll intervals: nothing processes it while the worker is down.
    await page.waitForTimeout(4_000);
    await expect(page.getByTestId("job-state")).toHaveAttribute("data-job-state", "queued");
  } finally {
    composeWorker("start");
  }
  await expect(page.getByTestId("job-state")).toHaveAttribute("data-job-state", "succeeded", { timeout: 45_000 });
  await expect(page.getByTestId("image-panel-after")).toBeVisible();
  test.info().annotations.push({ type: "backend", description: backend });
});
