import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";
import { renderApp } from "../test-utils/render";
import { useMockBackend } from "../test-utils/mockServer";

describe("review flow with the deterministic fixture backend", () => {
  useMockBackend();

  // The longest test in the suite: one full pass through every screen under jsdom.
  it("creates a site, searches scenes, compares two dates and appends a review", async () => {
    const { user } = renderApp("/sites/new");

    await user.click(screen.getByRole("button", { name: "Fill in example" }));
    await user.click(screen.getByRole("button", { name: "Save site" }));

    expect(
      await screen.findByRole("heading", { name: "Synthetic Site A", level: 1 }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Search scenes" }));
    const table = await screen.findByTestId("scene-table");
    expect(within(table).getAllByRole("row")).toHaveLength(7);

    await user.click(screen.getByRole("button", { name: /synthetic-scene-0002.*as before/ }));
    await user.click(screen.getByRole("button", { name: /synthetic-scene-0005.*as after/ }));
    await user.click(screen.getByRole("button", { name: "Start comparison" }));

    expect(await screen.findByTestId("job-progress")).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByTestId("job-state")).toHaveAttribute("data-job-state", "succeeded"),
    );
    expect(await screen.findByAltText(/Before rendered image/)).toBeInTheDocument();

    await user.click(screen.getByRole("radio", { name: "Change observed" }));
    await user.click(screen.getByLabelText(/Note/));
    await user.paste("New structure in the south-west.");
    await user.click(screen.getByRole("button", { name: "Add review" }));
    const items = await screen.findAllByTestId("review-item");
    expect(items[0]).toHaveTextContent("Change observed");
    expect(items[0]).toHaveTextContent("local-demo-user");
  }, 60_000);
});
