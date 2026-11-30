import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { createSite, startComparison, uniqueName } from "./helpers";

// Automated checks only; they do not replace a manual or screen-reader review.
test("no serious or critical axe violations on the main pages", async ({ page }) => {
  const results: Record<string, string[]> = {};
  async function scan(label: string): Promise<void> {
    // Scan settled pages, not a loading state (spinners come and go).
    await expect(page.getByRole("status").filter({ hasText: /Loading|Searching/ })).toHaveCount(0);
    const { violations } = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa"]).analyze();
    results[label] = violations
      .filter((v) => v.impact === "serious" || v.impact === "critical")
      .map((v) => `${v.id}: ${v.help} (${v.nodes.length} nodes) ${v.nodes.map((n) => `${n.target.join(" ")} :: ${n.any[0]?.message ?? ""}`).join(" | ")}`);
  }

  await page.goto("/sites");
  await expect(page.locator("#main").getByRole("link", { name: "Create site" })).toBeVisible();
  await scan("sites");
  await page.goto("/sites/new");
  await expect(page.getByLabel(/^Name/)).toBeVisible();
  await scan("sites/new");
  await createSite(page, uniqueName("E2E axe"));
  await page.getByRole("button", { name: "Search scenes" }).click();
  await expect(page.getByTestId("scene-table")).toBeVisible();
  await scan("site page");
  await startComparison(page, "synthetic-scene-0001", "synthetic-scene-0005");
  await expect(page.getByTestId("job-state")).toHaveAttribute("data-job-state", "succeeded");
  await scan("comparison page");

  expect(results).toEqual({ sites: [], "sites/new": [], "site page": [], "comparison page": [] });
});
