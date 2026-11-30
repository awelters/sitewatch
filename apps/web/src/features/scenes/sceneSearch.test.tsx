import { screen, waitFor, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vite-plus/test";
import { useMockBackend } from "../../test-utils/mockServer";
import { renderApp } from "../../test-utils/render";

const SITE_A = "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10";
const SITE_B = "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e11";
const WIDE = "start=2022-05-01&end=2022-10-31";

async function siteIdFor(name: string): Promise<string> {
  const { listSites } = await import("../../generated/api");
  const { data } = await listSites({ limit: 100 });
  return (data as { items: { id: string; name: string }[] }).items.find((s) => s.name === name)!.id;
}

const searchRequests = (requests: { method: string; path: string }[]) =>
  requests.filter((r) => r.method === "POST" && r.path.endsWith("/scene-searches"));

describe("scene search", () => {
  const { backend, server } = useMockBackend();

  it("lists scenes oldest first with UTC acquisition time, provenance and a data-mode label", async () => {
    const { user } = renderApp(`/sites/${SITE_A}`);
    await screen.findByRole("heading", { name: "Synthetic Site A" });
    expect(screen.getByTestId("search-idle")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Search scenes" }));

    const table = await screen.findByTestId("scene-table");
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(6);
    expect(rows[0]).toHaveTextContent("2022-05-10 17:05 UTC");
    expect(rows[5]).toHaveTextContent("2022-10-31 17:15 UTC");
    expect(rows[0]).toHaveTextContent("synthetic / synthetic-demo");
    expect(screen.getByTestId("searched-at")).toHaveTextContent("2026-11-25 16:05 UTC");
    expect(screen.getByTestId("searched-at")).toHaveTextContent(
      "not when the scenes were acquired",
    );
    expect(
      within(screen.getByRole("region", { name: "Find scenes" })).getByTestId("result-data-mode"),
    ).toHaveTextContent("Demo data, not satellite imagery");
    expect(screen.getByTestId("location")).toHaveTextContent(`?${WIDE}`);
  });

  it("shows unknown cloud cover as Unknown, never 0, and keeps real zeros", async () => {
    renderApp(`/sites/${SITE_A}?${WIDE}`);
    const unknown = await screen.findByTestId("scene-row-synthetic-scene-0002");
    expect(within(unknown).getByTestId("scene-cloud")).toHaveTextContent("Unknown");
    expect(within(unknown).getByTestId("scene-cloud")).not.toHaveTextContent("0%");
    expect(
      within(screen.getByTestId("scene-row-synthetic-scene-0004")).getByTestId("scene-cloud"),
    ).toHaveTextContent("0%");
    expect(screen.getByTestId("cloud-note")).toHaveTextContent(
      "not the share of this site that is clear",
    );
  });

  it("reports footprint coverage of the site separately from scene cloud", async () => {
    renderApp(`/sites/${SITE_A}?${WIDE}`);
    const row = await screen.findByTestId("scene-row-synthetic-scene-0001");
    expect(row).toHaveTextContent("100%");
    expect(
      screen.getByRole("columnheader", { name: /Footprint coverage of site/ }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("columnheader", { name: /Scene cloud cover \(whole scene\)/ }),
    ).toBeInTheDocument();
  });

  it("applies the cloud filter but keeps scenes with unknown cloud cover", async () => {
    renderApp(`/sites/${SITE_A}?${WIDE}&maxCloud=40`);
    await screen.findByTestId("scene-table");
    expect(
      screen.getAllByTestId(/^scene-row-/).map((row) => row.getAttribute("data-testid")),
    ).toEqual([
      "scene-row-synthetic-scene-0001",
      "scene-row-synthetic-scene-0002",
      "scene-row-synthetic-scene-0004",
      "scene-row-synthetic-scene-0005",
    ]);
  });

  it("pages through results with the server's cursor", async () => {
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}&limit=4`);
    await screen.findByTestId("scene-table");
    expect(screen.getByTestId("scene-count")).toHaveTextContent("4 scenes loaded");
    await user.click(screen.getByRole("button", { name: "Load more scenes" }));
    await waitFor(() =>
      expect(screen.getByTestId("scene-count")).toHaveTextContent("6 scenes loaded"),
    );
    expect(screen.queryByRole("button", { name: "Load more scenes" })).not.toBeInTheDocument();
    const bodies = searchRequests(backend.requests).map(
      (r) => (r as unknown as { body: { cursor?: string } }).body,
    );
    expect(bodies[0].cursor).toBeUndefined();
    expect(typeof bodies[1].cursor).toBe("string");
  });

  it("shows an empty state when no scene covers the site or the provider has none", async () => {
    renderApp(`/sites/${SITE_B}?${WIDE}`);
    expect(await screen.findByTestId("search-empty")).toHaveTextContent("No scenes match");
    expect(screen.queryByTestId("scene-table")).not.toBeInTheDocument();
  });

  it("shows provider denial as a permission state without retrying on its own", async () => {
    renderApp(`/sites/${await siteIdFor("fake-outcome:access-denied")}?${WIDE}`);
    const error = await screen.findByTestId("error-state");
    expect(error).toHaveAttribute("data-error-category", "denied");
    expect(error).toHaveTextContent("denied access");
    expect(searchRequests(backend.requests)).toHaveLength(1);
  });

  it("honours Retry-After on a rate-limited search and holds the retry button", async () => {
    renderApp(`/sites/${await siteIdFor("fake-outcome:rate-limited")}?${WIDE}`);
    const error = await screen.findByTestId("error-state");
    expect(error).toHaveAttribute("data-error-category", "rate_limited");
    expect(screen.getByRole("button", { name: /Try again in \d s/ })).toBeDisabled();
    expect(within(error).getByRole("status")).toHaveTextContent("The server asked to wait");
  });

  it("shows a timeout and retries the search on request", async () => {
    const { user } = renderApp(`/sites/${await siteIdFor("fake-outcome:timeout")}?${WIDE}`);
    expect(await screen.findByTestId("error-state")).toHaveAttribute(
      "data-error-category",
      "timeout",
    );
    expect(searchRequests(backend.requests)).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(searchRequests(backend.requests)).toHaveLength(2));
  });

  it("keeps earlier results and says they may be stale when a refresh fails", async () => {
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    await screen.findByTestId("scene-table");
    server.use(
      http.post("*/api/sites/:siteId/scene-searches", () =>
        HttpResponse.json(
          {
            type: "about:blank",
            title: "Unavailable",
            status: 503,
            code: "unavailable",
            requestId: "stale-test-1",
          },
          { status: 503, headers: { "Content-Type": "application/problem+json" } },
        ),
      ),
    );
    await user.click(screen.getByRole("button", { name: "Search scenes" }));
    expect(await screen.findByTestId("stale-results")).toBeInTheDocument();
    expect(screen.getByTestId("scene-table")).toBeInTheDocument();
    expect(screen.getByTestId("error-state")).toHaveAttribute("data-error-category", "unavailable");
  });

  it("rejects a bad interval in the form without calling the server", async () => {
    renderApp(`/sites/${SITE_A}?start=2022-10-31&end=2022-05-01`);
    expect(await screen.findByText(/end date must be after the start date/)).toBeInTheDocument();
    expect(searchRequests(backend.requests)).toHaveLength(0);
  });
});

describe("cancelling searches", () => {
  const { server } = useMockBackend();

  // Holds the request open until the browser aborts it, and records that it did.
  function hangUntilAborted(log: { aborted: number; started: number }) {
    server.use(
      http.post("*/api/sites/:siteId/scene-searches", async ({ request }) => {
        log.started += 1;
        await new Promise<void>((resolve) => {
          request.signal.addEventListener("abort", () => {
            log.aborted += 1;
            resolve();
          });
        });
        return HttpResponse.error();
      }),
    );
  }

  it("aborts the network request and shows no failure when the user cancels", async () => {
    const log = { aborted: 0, started: 0 };
    hangUntilAborted(log);
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    await user.click(await screen.findByRole("button", { name: "Cancel search" }));
    await waitFor(() => expect(log.aborted).toBe(1));
    expect(await screen.findByTestId("search-cancelled")).toBeInTheDocument();
    expect(screen.queryByTestId("error-state")).not.toBeInTheDocument();
  });

  it("aborts an obsolete search when the filters change and shows only the newer results", async () => {
    const log = { aborted: 0, started: 0 };
    hangUntilAborted(log);
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    await waitFor(() => expect(log.started).toBe(1));

    server.resetHandlers();
    const cloud = screen.getByLabelText("Max scene cloud cover (%)");
    await user.type(cloud, "10");
    await user.click(screen.getByRole("button", { name: "Search scenes" }));

    await screen.findByTestId("scene-table");
    expect(log.aborted).toBe(1);
    // 0001 (5%), 0002 (unknown, kept) and 0004 (0%) pass the 10% filter.
    expect(screen.getAllByTestId(/^scene-row-/)).toHaveLength(3);
    expect(screen.queryByTestId("error-state")).not.toBeInTheDocument();
  });
});
