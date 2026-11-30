import { expect, test } from "@playwright/test";
import { createSite, startComparison, uniqueName } from "./helpers";

test("create site, search, compare, view artifacts, review, reload", async ({ page, request }) => {
  const name = uniqueName("E2E happy");
  await createSite(page, name);
  await expect(page.getByTestId("data-mode-label")).toContainText("Demo data, not satellite imagery");

  await startComparison(page, "synthetic-scene-0001", "synthetic-scene-0005");
  await expect(page.getByTestId("job-state")).toHaveAttribute("data-job-state", "succeeded");
  const comparisonUrl = page.url();

  await expect(page.getByTestId("image-panel-before")).toBeVisible();
  await expect(page.getByTestId("image-panel-after")).toBeVisible();
  for (const alt of [/Before rendered image/, /After rendered image/]) {
    const img = page.getByAltText(alt);
    await expect(img).toBeVisible();
    await expect.poll(() => img.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThan(0);
  }
  await expect(page.getByTestId("attribution")).toContainText("Synthetic demonstration data");
  await expect(page.getByTestId("provenance")).toBeVisible();

  await page.getByLabel("Change observed").check();
  await page.getByLabel("Note (optional)").fill("New structure visible in the north-east corner.");
  await page.getByRole("button", { name: "Add review" }).click();
  await expect(page.getByTestId("review-item").first()).toContainText("New structure visible");

  await page.goto(comparisonUrl);
  await expect(page.getByTestId("job-state")).toHaveAttribute("data-job-state", "succeeded");
  await expect(page.getByTestId("review-item").first()).toContainText("New structure visible");
  await expect(page.getByTestId("review-count")).toContainText("1");

  // A caller-supplied request id must survive the proxy so browser, proxy and backend logs correlate.
  const response = await request.get("/api/health/live", { headers: { "X-Request-Id": "e2e-correlation-1" } });
  expect(response.headers()["x-request-id"]).toBe("e2e-correlation-1");
});
