import { screen, waitFor, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vite-plus/test";
import { useMockBackend } from "../../test-utils/mockServer";
import { renderApp } from "../../test-utils/render";

const SEED_COMPARISON = "9c8f7e6d-5b4a-4c3d-8e2f-1a0b9c8d7e6f";

const reviewPosts = (requests: { method: string; path: string; body: unknown }[]) =>
  requests.filter((r) => r.method === "POST" && r.path.endsWith("/reviews"));

describe("review history", () => {
  useMockBackend();

  it("pages older reviews on request, newest first, until none remain", async () => {
    const { user } = renderApp(`/comparisons/${SEED_COMPARISON}`);
    const list = await screen.findByTestId("review-list");
    expect(within(list).getAllByTestId("review-item")).toHaveLength(10);
    expect(screen.getByTestId("review-count")).toHaveTextContent(
      "Showing 10 of 23 reviews, newest first.",
    );
    expect(within(list).getAllByTestId("review-item")[0]).toHaveTextContent("Seeded review 23");

    await user.click(screen.getByRole("button", { name: "Load older reviews" }));
    await waitFor(() => expect(screen.getAllByTestId("review-item")).toHaveLength(20));
    await user.click(screen.getByRole("button", { name: "Load older reviews" }));
    await waitFor(() => expect(screen.getAllByTestId("review-item")).toHaveLength(23));
    expect(screen.queryByRole("button", { name: "Load older reviews" })).not.toBeInTheDocument();
    const items = screen.getAllByTestId("review-item");
    expect(items[22]).toHaveTextContent("Seeded review 1");
  });

  it("shows a review without a note as 'No note' and labels the reviewer as a demo label", async () => {
    renderApp(`/comparisons/${SEED_COMPARISON}`);
    const items = await screen.findAllByTestId("review-item");
    // Reviews 20 and 16 are seeded without a note; 23 down to 14 are on the first two pages.
    const noNote = items.find((item) => item.textContent?.includes("No note"));
    expect(noNote).toBeDefined();
    expect(items[0]).toHaveTextContent("local-demo-user");
    expect(items[0]).toHaveTextContent("a local demo label, not a verified identity");
  });
});

describe("appending a review", () => {
  const { backend, server } = useMockBackend();

  it("appends with no note (omitted, stored as null) and keeps the earlier reviews", async () => {
    const { user } = renderApp(`/comparisons/${SEED_COMPARISON}`);
    await screen.findByTestId("review-list");
    await user.click(screen.getByRole("radio", { name: "Uncertain" }));
    await user.click(screen.getByRole("button", { name: "Add review" }));

    await waitFor(() =>
      expect(screen.getByTestId("review-count")).toHaveTextContent("of 24 reviews"),
    );
    const items = screen.getAllByTestId("review-item");
    expect(items[0]).toHaveTextContent("Uncertain");
    expect(items[0]).toHaveTextContent("No note");
    expect(items[1]).toHaveTextContent("Seeded review 23");
    expect(reviewPosts(backend.requests)[0].body).toEqual({ decision: "uncertain" });
    expect(screen.getByText("Review added. Earlier reviews are kept.")).toBeInTheDocument();
  });

  it("sends the note when there is one and says a visual difference is not a finding", async () => {
    const { user } = renderApp(`/comparisons/${SEED_COMPARISON}`);
    await screen.findByTestId("review-list");
    expect(screen.getByText(/does not establish what changed or why/)).toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: "Change observed" }));
    await user.type(screen.getByLabelText("Note (optional)"), "New structure, south-west.");
    await user.click(screen.getByRole("button", { name: "Add review" }));
    await waitFor(() =>
      expect(screen.getAllByTestId("review-item")[0]).toHaveTextContent(
        "New structure, south-west.",
      ),
    );
    expect(reviewPosts(backend.requests)[0].body).toEqual({
      decision: "change_observed",
      note: "New structure, south-west.",
    });
  });

  it("requires a decision and limits the note length before calling the server", async () => {
    const { user } = renderApp(`/comparisons/${SEED_COMPARISON}`);
    await screen.findByTestId("review-list");
    await user.click(screen.getByRole("button", { name: "Add review" }));
    expect(screen.getByText("Choose a decision.")).toBeInTheDocument();

    await user.click(screen.getByRole("radio", { name: "No change" }));
    await user.click(screen.getByLabelText("Note (optional)"));
    await user.paste("x".repeat(2001));
    await user.click(screen.getByRole("button", { name: "Add review" }));
    expect(screen.getByText("The note may have at most 2000 characters.")).toBeInTheDocument();
    expect(reviewPosts(backend.requests)).toHaveLength(0);
  });

  it("shows a server pointer for the note on the note field", async () => {
    server.use(
      http.post(
        "*/api/comparisons/:id/reviews",
        () =>
          HttpResponse.json(
            {
              type: "about:blank",
              title: "Validation failed",
              status: 400,
              code: "validation_failed",
              requestId: "review-test-1",
              errors: [{ pointer: "/note", message: "note contains unsupported text" }],
            },
            { status: 400, headers: { "Content-Type": "application/problem+json" } },
          ),
        { once: true },
      ),
    );
    const { user } = renderApp(`/comparisons/${SEED_COMPARISON}`);
    await screen.findByTestId("review-list");
    await user.click(screen.getByRole("radio", { name: "No change" }));
    await user.click(screen.getByRole("button", { name: "Add review" }));
    expect(await screen.findByText("note contains unsupported text")).toBeInTheDocument();
    expect(screen.getByLabelText("Note (optional)")).toBeInvalid();
  });
});
