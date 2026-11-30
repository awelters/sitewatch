import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";
import { useMockBackend } from "../test-utils/mockServer";
import { renderApp } from "../test-utils/render";

const SITE_A = "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10";
const SEED_COMPARISON = "9c8f7e6d-5b4a-4c3d-8e2f-1a0b9c8d7e6f";
const WIDE = "start=2022-05-01&end=2022-10-31";
const DEMO_LABEL = "Data mode: Demo data, not satellite imagery";

describe("data mode label", () => {
  useMockBackend();

  it.each([
    ["site list", "/sites"],
    ["create site", "/sites/new"],
    ["site detail", `/sites/${SITE_A}`],
    ["comparison", `/comparisons/${SEED_COMPARISON}`],
    ["unknown route", "/nope"],
    ["failed load", "/comparisons/9c8f7e6d-5b4a-4c3d-8e2f-1a0b9c8d0000"],
  ])("is visible on the %s page", async (_name, path) => {
    renderApp(path);
    const banner = screen.getByTestId("data-mode-label");
    expect(banner).toHaveTextContent(DEMO_LABEL);
    expect(banner).toHaveAttribute("data-data-mode", "synthetic_demo");
    await waitFor(() => expect(screen.getByRole("main")).toBeInTheDocument());
  });

  it("never claims demo data for another mode, and never says live Planet for the default", () => {
    renderApp("/sites", { config: { dataMode: "planet_sandbox" } });
    expect(screen.getByTestId("data-mode-label")).toHaveTextContent(
      "Data mode: Planet Sandbox sample data",
    );
    expect(screen.getByTestId("data-mode-label")).not.toHaveTextContent("Demo data");
  });
});

describe("keyboard operation", () => {
  useMockBackend();

  it("offers a skip link first and moves focus to the content after navigating", async () => {
    const { user } = renderApp("/sites");
    await user.tab();
    expect(screen.getByRole("link", { name: "Skip to main content" })).toHaveFocus();

    await user.click(
      within(screen.getByRole("navigation", { name: "Main" })).getByRole("link", {
        name: "Create site",
      }),
    );
    expect(
      await screen.findByRole("heading", { name: "Create site", level: 1 }),
    ).toBeInTheDocument();
    expect(screen.getByRole("main")).toHaveFocus();
  });

  it("submits the create-site form with Enter from the name field", async () => {
    const { user } = renderApp("/sites/new");
    await user.click(screen.getByLabelText(/^Name/));
    await user.keyboard("{Enter}");
    expect(screen.getByText("Name is required.")).toBeInTheDocument();
  });

  it("selects before/after scenes with Enter and Space", async () => {
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    const before = await screen.findByRole("button", { name: /synthetic-scene-0002.*as before/ });
    before.focus();
    await user.keyboard("{Enter}");
    expect(before).toHaveAttribute("aria-pressed", "true");
    const after = screen.getByRole("button", { name: /synthetic-scene-0005.*as after/ });
    after.focus();
    await user.keyboard(" ");
    expect(after).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: "Start comparison" })).toBeEnabled();
  });

  it("chooses a review decision with the arrow keys", async () => {
    const { user } = renderApp(`/comparisons/${SEED_COMPARISON}`);
    const first = await screen.findByRole("radio", { name: "Change observed" });
    first.focus();
    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("radio", { name: "No change" })).toBeChecked();
  });

  it("gives the map a text alternative with the site's coordinates", async () => {
    renderApp(`/sites/${SITE_A}`);
    await screen.findByRole("heading", { name: "Synthetic Site A", level: 1 });
    expect(screen.getByRole("region", { name: /Map of Synthetic Site A/ })).toBeInTheDocument();
    expect(
      screen.getByText(/Text alternative: coordinates for Synthetic Site A/),
    ).toBeInTheDocument();
    expect(screen.getByText(/Bounding box: west -93.30500, south 44.94700/)).toBeInTheDocument();
  });
});
