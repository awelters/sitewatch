import { screen, waitFor, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vite-plus/test";
import { createComparisonFor } from "../../test-utils/api";
import { useMockBackend } from "../../test-utils/mockServer";
import { renderApp } from "../../test-utils/render";

const SITE_A = "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10";
const SEED_COMPARISON = "9c8f7e6d-5b4a-4c3d-8e2f-1a0b9c8d7e6f";
const WIDE = "start=2022-05-01&end=2022-10-31";
const KEY_PATTERN = /^[A-Za-z0-9._~-]{8,128}$/;

const problem = (status: number, code: string, extra: Record<string, unknown> = {}) =>
  HttpResponse.json(
    { type: "about:blank", title: "Problem", status, code, requestId: "cmp-test-0001", ...extra },
    { status, headers: { "Content-Type": "application/problem+json" } },
  );

type User = ReturnType<typeof renderApp>["user"];
const pick = async (user: User, role: "before" | "after", item: string) =>
  user.click(await screen.findByRole("button", { name: new RegExp(`${item}.*as ${role}`) }));

describe("starting a comparison", () => {
  const { backend, server } = useMockBackend();

  it("re-sends the same Idempotency-Key when the same request is retried", async () => {
    const keys: (string | null)[] = [];
    server.use(
      http.post(
        "*/api/comparisons",
        ({ request }) => {
          keys.push(request.headers.get("idempotency-key"));
          return problem(503, "unavailable");
        },
        { once: true },
      ),
    );
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    await pick(user, "before", "synthetic-scene-0002");
    await pick(user, "after", "synthetic-scene-0005");
    await user.click(screen.getByRole("button", { name: "Start comparison" }));

    const error = await screen.findByTestId("error-state");
    expect(error).toHaveAttribute("data-error-category", "unavailable");
    await user.click(screen.getByRole("button", { name: "Retry same request" }));

    await waitFor(() =>
      expect(screen.getByTestId("location")).toHaveTextContent(/^\/comparisons\//),
    );
    const second = backend.requests.find(
      (r) => r.method === "POST" && r.path === "/api/comparisons",
    );
    expect(keys[0]).toMatch(KEY_PATTERN);
    expect(second?.idempotencyKey).toBe(keys[0]);
    expect(second?.body).toMatchObject({ siteId: SITE_A });
  });

  it("uses a new key once the selection changes", async () => {
    const keys: (string | null)[] = [];
    server.use(
      http.post("*/api/comparisons", ({ request }) => {
        keys.push(request.headers.get("idempotency-key"));
        return problem(503, "unavailable");
      }),
    );
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    await pick(user, "before", "synthetic-scene-0002");
    await pick(user, "after", "synthetic-scene-0005");
    await user.click(screen.getByRole("button", { name: "Start comparison" }));
    await screen.findByTestId("error-state");
    await user.click(screen.getByRole("button", { name: "Retry same request" }));
    await waitFor(() => expect(keys).toHaveLength(2));

    await pick(user, "after", "synthetic-scene-0006");
    await user.click(screen.getByRole("button", { name: "Start comparison" }));
    await waitFor(() => expect(keys).toHaveLength(3));

    expect(keys[1]).toBe(keys[0]);
    expect(keys[2]).not.toBe(keys[0]);
    expect(keys[2]).toMatch(KEY_PATTERN);
  });

  it("explains impossible selections and blocks the request", async () => {
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    const start = await screen.findByRole("button", { name: "Start comparison" });
    expect(start).toBeDisabled();
    expect(screen.getByTestId("selected-before")).toHaveTextContent("not selected");

    await pick(user, "before", "synthetic-scene-0005");
    await pick(user, "after", "synthetic-scene-0005");
    expect(screen.getByText("Before and After must be different scenes.")).toBeInTheDocument();

    await pick(user, "after", "synthetic-scene-0002");
    expect(screen.getByText("Before must be acquired earlier than After.")).toBeInTheDocument();
    expect(start).toBeDisabled();
    expect(backend.requests.filter((r) => r.path === "/api/comparisons")).toHaveLength(0);
  });

  it("shows the server's pointer for a rejected scene", async () => {
    server.use(
      http.post("*/api/comparisons", () =>
        problem(400, "validation_failed", {
          errors: [
            {
              pointer: "/afterSceneId",
              message: "The scene footprint does not intersect the site.",
            },
          ],
        }),
      ),
    );
    const { user } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    await pick(user, "before", "synthetic-scene-0002");
    await pick(user, "after", "synthetic-scene-0005");
    await user.click(screen.getByRole("button", { name: "Start comparison" }));
    expect(await screen.findByTestId("comparison-field-errors")).toHaveTextContent(
      "does not intersect the site. (/afterSceneId)",
    );
  });

  it("keeps the picks in the shared store as ids only and toggles them off again", async () => {
    const { user, store } = renderApp(`/sites/${SITE_A}?${WIDE}`);
    await pick(user, "before", "synthetic-scene-0002");
    const before = screen.getByRole("button", { name: /synthetic-scene-0002.*as before/ });
    expect(before).toHaveAttribute("aria-pressed", "true");
    expect(store.getState().comparisonUi).toEqual({
      siteId: SITE_A,
      beforeSceneId: "0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01",
      afterSceneId: null,
      panelView: "both",
    });
    await user.click(before);
    expect(before).toHaveAttribute("aria-pressed", "false");
    expect(store.getState().comparisonUi.beforeSceneId).toBeNull();
  });
});

describe("job progress", () => {
  const { backend } = useMockBackend();
  const jobPolls = () =>
    backend.requests.filter((r) => r.method === "GET" && r.path.startsWith("/api/jobs/"));
  const settle = () => new Promise((resolve) => setTimeout(resolve, 200));

  it("polls queued, running, succeeded and then stops", async () => {
    const { accepted } = await createComparisonFor("Synthetic Site A", "progress-key-1");
    renderApp(`/comparisons/${accepted.comparisonId}`);
    await waitFor(() =>
      expect(screen.getByTestId("job-state")).toHaveAttribute("data-job-state", "succeeded"),
    );
    expect(screen.getByTestId("job-attempts")).toHaveTextContent("Attempt 1 of 3");
    await settle();
    expect(jobPolls()).toHaveLength(3);
    expect(await screen.findByTestId("image-panel-after")).toBeInTheDocument();
  });

  it("shows a non-retryable failure safely and stops polling", async () => {
    const { accepted } = await createComparisonFor(
      "fake-outcome:processing-failed",
      "progress-key-2",
    );
    renderApp(`/comparisons/${accepted.comparisonId}`);
    const failure = await screen.findByTestId("job-failure");
    expect(failure).toHaveAttribute("data-failure-code", "processing_failed");
    expect(failure).toHaveTextContent("Image processing failed");
    expect(failure).toHaveTextContent("The images could not be processed.");
    expect(failure).toHaveTextContent("unlikely to help");
    await settle();
    expect(jobPolls()).toHaveLength(3);
    expect(screen.queryByTestId("image-panel-before")).not.toBeInTheDocument();
    expect(screen.queryByRole("form", { name: "Add a review" })).not.toBeInTheDocument();
  });

  it("follows a retryable upstream failure through its attempts and then stops", async () => {
    const { accepted } = await createComparisonFor("fake-outcome:render-timeout", "progress-key-3");
    renderApp(`/comparisons/${accepted.comparisonId}`);
    const failure = await screen.findByTestId("job-failure");
    expect(failure).toHaveAttribute("data-failure-code", "upstream_timeout");
    expect(failure).toHaveTextContent("may be temporary");
    expect(screen.getByTestId("job-attempts")).toHaveTextContent("Attempt 3 of 3");
    await settle();
    expect(jobPolls()).toHaveLength(7);
  });

  it("shows a denied render as a provider access problem", async () => {
    const { accepted } = await createComparisonFor("fake-outcome:render-denied", "progress-key-4");
    renderApp(`/comparisons/${accepted.comparisonId}`);
    const failure = await screen.findByTestId("job-failure");
    expect(failure).toHaveAttribute("data-failure-code", "upstream_denied");
    expect(failure).toHaveTextContent("denied access");
  });

  it("shows a missing comparison as not found without a pointless retry", async () => {
    renderApp("/comparisons/9c8f7e6d-5b4a-4c3d-8e2f-1a0b9c8d0000");
    const error = await screen.findByTestId("error-state");
    expect(error).toHaveAttribute("data-error-category", "not_found");
    expect(within(error).queryByRole("button")).not.toBeInTheDocument();
  });
});

describe("comparison results", () => {
  useMockBackend();

  it("shows two separate image panels that keep their shape and print their bounds", async () => {
    const { user, store } = renderApp(`/comparisons/${SEED_COMPARISON}`);
    const before = await screen.findByAltText(
      /Before rendered image, acquired 2022-06-14 17:10 UTC/,
    );
    const after = await screen.findByAltText(/After rendered image, acquired 2022-09-27 17:12 UTC/);
    for (const image of [before, after]) {
      expect(image).toHaveAttribute("width", "128");
      expect(image).toHaveAttribute("height", "128");
      expect(image).toHaveStyle({ aspectRatio: "128 / 128", objectFit: "contain", height: "auto" });
    }
    const caption = screen.getByTestId("image-caption-before");
    expect(caption).toHaveTextContent("EPSG:4326");
    expect(caption).toHaveTextContent(
      "west -93.30500, south 44.94700, east -93.29500, north 44.95300",
    );
    expect(caption).toHaveTextContent("128 x 128 px");

    // The images are not draped over the map: only their bounds are outlined there.
    const map = screen.getByTestId("geo-map");
    expect(map.querySelector(".leaflet-image-layer")).toBeNull();
    expect(map.querySelector("img.leaflet-image-layer, .leaflet-overlay-pane img")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Before only" }));
    expect(screen.queryByTestId("image-panel-after")).not.toBeInTheDocument();
    expect(store.getState().comparisonUi.panelView).toBe("before");
  });

  it("always shows attribution, licence, source items and the data mode", async () => {
    renderApp(`/comparisons/${SEED_COMPARISON}`);
    const provenance = await screen.findByTestId("provenance");
    expect(within(provenance).getByTestId("attribution")).toHaveTextContent(
      "Synthetic demonstration data generated by SiteWatch. Not satellite imagery.",
    );
    expect(provenance).toHaveTextContent(/Licence\s*CC0-1\.0/);
    expect(provenance).toHaveTextContent("synthetic-scene-0002, synthetic-scene-0005");
    expect(provenance).toHaveTextContent("whole-scene cloud cover Unknown");
    expect(within(provenance).getByTestId("result-data-mode")).toHaveTextContent(
      "Demo data, not satellite imagery",
    );
    expect(provenance).toHaveTextContent("Mosaicking");
  });

  it("shows each missing artifact as a not-found state instead of a broken image", async () => {
    const { accepted } = await createComparisonFor(
      "fake-outcome:missing-artifacts",
      "missing-key-1",
    );
    renderApp(`/comparisons/${accepted.comparisonId}`);
    await waitFor(() => expect(screen.getAllByTestId("error-state")).toHaveLength(2));
    for (const state of screen.getAllByTestId("error-state")) {
      expect(state).toHaveAttribute("data-error-category", "not_found");
    }
    expect(screen.queryByRole("img")).not.toBeInTheDocument();
  });
});
