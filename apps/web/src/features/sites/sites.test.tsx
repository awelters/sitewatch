import { screen, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vite-plus/test";
import { useMockBackend } from "../../test-utils/mockServer";
import { renderApp } from "../../test-utils/render";

const problem = (status: number, code: string, extra: Record<string, unknown> = {}) =>
  HttpResponse.json(
    { type: "about:blank", title: "Problem", status, code, requestId: "test-request-1", ...extra },
    { status, headers: { "Content-Type": "application/problem+json" } },
  );

describe("site list", () => {
  const { server } = useMockBackend();

  it("lists the seeded sites with area and links to their detail page", async () => {
    renderApp("/sites");
    const link = await screen.findByRole("link", { name: "Synthetic Site A" });
    expect(link).toHaveAttribute("href", "/sites/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10");
    const row = link.closest("tr")!;
    expect(within(row).getByText(/m²/)).toBeInTheDocument();
  });

  it("shows an empty state", async () => {
    server.use(http.get("*/api/sites", () => HttpResponse.json({ items: [], nextCursor: null })));
    renderApp("/sites");
    expect(await screen.findByTestId("sites-empty")).toBeInTheDocument();
  });

  it("shows a failed response as an error state and recovers on retry", async () => {
    server.use(http.get("*/api/sites", () => problem(503, "unavailable"), { once: true }));
    const { user } = renderApp("/sites");
    expect(await screen.findByTestId("error-state")).toHaveAttribute(
      "data-error-category",
      "unavailable",
    );
    expect(screen.getByText("Reference: test-request-1")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("link", { name: "Synthetic Site A" })).toBeInTheDocument();
    expect(screen.queryByTestId("error-state")).not.toBeInTheDocument();
  });
});

describe("create site", () => {
  const { backend, server } = useMockBackend();
  const posts = () => backend.requests.filter((r) => r.method === "POST");

  const geoJsonMode = async (user: ReturnType<typeof renderApp>["user"], text: string) => {
    await user.type(screen.getByLabelText(/^Name/), "Pasted site");
    await user.click(screen.getByRole("radio", { name: "Paste GeoJSON" }));
    const box = screen.getByRole("textbox", { name: "GeoJSON geometry" });
    await user.click(box);
    await user.paste(text);
  };

  it("blocks an empty form on the client and puts each message on its field", async () => {
    const { user } = renderApp("/sites/new");
    await user.click(screen.getByRole("button", { name: "Save site" }));
    expect(screen.getByText("Name is required.")).toBeInTheDocument();
    expect(screen.getByText("Enter a number for west.")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("Fix the highlighted fields");
    expect(posts()).toHaveLength(0);
  });

  it("checks ring closure and the antimeridian rule without calling the server", async () => {
    const { user } = renderApp("/sites/new");
    await geoJsonMode(
      user,
      JSON.stringify({
        type: "Polygon",
        coordinates: [
          [
            [-93.3, 44.9],
            [-93.29, 44.9],
            [-93.29, 44.91],
            [-93.3, 44.91],
          ],
        ],
      }),
    );
    await user.click(screen.getByRole("button", { name: "Save site" }));
    expect(await screen.findByText(/Ring is not closed/)).toBeInTheDocument();
    expect(posts()).toHaveLength(0);

    await user.clear(screen.getByRole("textbox", { name: "GeoJSON geometry" }));
    await user.click(screen.getByRole("textbox", { name: "GeoJSON geometry" }));
    await user.paste(
      JSON.stringify({
        type: "Polygon",
        coordinates: [
          [
            [179.5, 10],
            [-179.5, 10],
            [-179.5, 11],
            [179.5, 11],
            [179.5, 10],
          ],
        ],
      }),
    );
    await user.click(screen.getByRole("button", { name: "Save site" }));
    expect(await screen.findByText(/antimeridian/)).toBeInTheDocument();
    expect(posts()).toHaveLength(0);
  });

  it("shows server 400 pointers on the geometry field (self-intersection is a server rule)", async () => {
    const { user } = renderApp("/sites/new");
    await geoJsonMode(
      user,
      JSON.stringify({
        type: "Polygon",
        coordinates: [
          [
            [-93.3, 44.9],
            [-93.29, 44.91],
            [-93.29, 44.9],
            [-93.3, 44.91],
            [-93.3, 44.9],
          ],
        ],
      }),
    );
    await user.click(screen.getByRole("button", { name: "Save site" }));
    const errors = await screen.findByTestId("geometry-errors");
    expect(await within(errors).findByText(/ring crosses itself/)).toBeInTheDocument();
    expect(posts()).toHaveLength(1);
    expect(screen.getByRole("textbox", { name: "GeoJSON geometry" })).toBeInvalid();
  });

  it("shows a server pointer for the name on the name field", async () => {
    server.use(
      http.post("*/api/sites", () =>
        problem(400, "validation_failed", {
          errors: [{ pointer: "/name", message: "name is already in use" }],
        }),
      ),
    );
    const { user } = renderApp("/sites/new");
    await user.click(screen.getByRole("button", { name: "Fill in example" }));
    await user.click(screen.getByRole("button", { name: "Save site" }));
    expect(await screen.findByText("name is already in use")).toBeInTheDocument();
    expect(screen.getByLabelText(/^Name/)).toBeInvalid();
  });

  it("saves a valid bounding box, then opens the new site", async () => {
    const { user } = renderApp("/sites/new");
    await user.click(screen.getByRole("button", { name: "Fill in example" }));
    expect(await screen.findByTestId("geo-map")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save site" }));
    expect(
      await screen.findByRole("heading", { name: "Synthetic Site A", level: 1 }),
    ).toBeInTheDocument();
    expect(posts()[0].body).toMatchObject({
      name: "Synthetic Site A",
      geometry: { type: "Polygon" },
    });
    expect(posts()[0].body).not.toHaveProperty("description");
  });

  it("fills a fake-provider outcome name from the demo list", async () => {
    const { user } = renderApp("/sites/new");
    await user.click(screen.getByRole("combobox", { name: /Demo outcome/ }));
    await user.click(
      await screen.findByRole("option", { name: /rate limited \(Retry-After 2 s\)/ }),
    );
    expect(screen.getByLabelText(/^Name/)).toHaveValue("fake-outcome:rate-limited");
  });
});
