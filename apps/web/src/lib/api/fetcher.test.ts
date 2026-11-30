// @vitest-environment node
//
// Proves the Fetch adapter against a mocked network (MSW). Node's fetch needs absolute URLs, so a
// wrapper resolves the app's same-origin `/api/...` paths against a test origin; the production
// code path is unchanged.
import { QueryClient, QueryObserver, type QueryObserverOptions } from "@tanstack/react-query";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";
import { getArtifact, getGetSiteQueryOptions, getSite } from "../../generated/api";
import { ApiError, apiFetch, isAbortError } from "./fetcher";

const ORIGIN = "http://sitewatch.test";
const SITE_ID = "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10";
const server = setupServer();

beforeAll(() => {
  // Start MSW first so `fetch` is patched, then wrap the PATCHED fetch to resolve relative URLs.
  server.listen({ onUnhandledFrame: "error" });
  const patchedFetch = globalThis.fetch;
  vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) =>
    patchedFetch(typeof input === "string" && input.startsWith("/") ? ORIGIN + input : input, init),
  );
});
afterEach(() => server.resetHandlers());
afterAll(() => {
  server.close();
  vi.unstubAllGlobals();
});

const problem = (over: Record<string, unknown> = {}) => ({
  type: "about:blank",
  title: "Not found",
  status: 404,
  code: "not_found",
  requestId: "req-1234abcd",
  ...over,
});

const siteBody = {
  id: SITE_ID,
  name: "Synthetic Site A",
  description: null,
  geometry: {
    type: "MultiPolygon",
    coordinates: [
      [
        [
          [-93.305, 44.947],
          [-93.295, 44.947],
          [-93.295, 44.953],
          [-93.305, 44.953],
          [-93.305, 44.947],
        ],
      ],
    ],
  },
  areaSquareMeters: 573400.5,
  createdAt: "2026-11-25T16:00:00Z",
  recentComparisons: [],
};

describe("test harness", () => {
  it("fails on an unmocked request instead of silently reaching the network", async () => {
    const err = (await apiFetch("/api/not-mocked").catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.kind).toBe("network");
  });
});

describe("successful responses", () => {
  it("returns parsed JSON with status and headers", async () => {
    server.use(http.get(`${ORIGIN}/api/sites/${SITE_ID}`, () => HttpResponse.json(siteBody)));
    const res = await getSite(SITE_ID);
    expect(res.status).toBe(200);
    expect(res.data).toMatchObject({ id: SITE_ID, description: null });
    expect(res.headers.get("content-type")).toContain("application/json");
  });

  it.each([204, 205])("handles an empty %i response without parsing a body", async (status) => {
    server.use(http.get(`${ORIGIN}/api/empty`, () => new HttpResponse(null, { status })));
    const res = await apiFetch<{ data: unknown; status: number }>("/api/empty");
    expect(res.status).toBe(status);
    expect(res.data).toBeUndefined();
  });

  it("handles a 200 with a zero-length body", async () => {
    server.use(
      http.get(
        `${ORIGIN}/api/blank`,
        () =>
          new HttpResponse("", { status: 200, headers: { "content-type": "application/json" } }),
      ),
    );
    const res = await apiFetch<{ data: unknown }>("/api/blank");
    expect(res.data).toBeUndefined();
  });

  it("returns binary artifacts as a Blob", async () => {
    const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 1, 2, 3]);
    server.use(
      http.get(
        `${ORIGIN}/api/artifacts/${SITE_ID}`,
        () => new HttpResponse(png, { headers: { "content-type": "image/png" } }),
      ),
    );
    const res = await getArtifact(SITE_ID);
    expect(res.data).toBeInstanceOf(Blob);
    const blob = res.data as unknown as Blob;
    expect(blob.type).toBe("image/png");
    expect(new Uint8Array(await blob.arrayBuffer())).toEqual(png);
  });
});

describe("failed responses reject with ApiError", () => {
  it("rejects a 404 problem+json and exposes code, requestId and the Problem", async () => {
    server.use(
      http.get(
        `${ORIGIN}/api/sites/${SITE_ID}`,
        () =>
          new HttpResponse(JSON.stringify(problem()), {
            status: 404,
            headers: { "content-type": "application/problem+json" },
          }),
      ),
    );
    const err = await getSite(SITE_ID).then(
      () => null,
      (e: unknown) => e,
    );
    expect(err).toBeInstanceOf(ApiError);
    const apiErr = err as ApiError;
    expect(apiErr.kind).toBe("http");
    expect(apiErr.status).toBe(404);
    expect(apiErr.code).toBe("not_found");
    expect(apiErr.requestId).toBe("req-1234abcd");
    expect(apiErr.message).toBe("Not found");
  });

  it("keeps per-field validation errors", async () => {
    server.use(
      http.get(`${ORIGIN}/api/sites/${SITE_ID}`, () =>
        HttpResponse.json(
          problem({
            status: 400,
            code: "validation_failed",
            title: "Validation failed",
            errors: [{ pointer: "/geometry", message: "ring is not closed" }],
          }),
          { status: 400, headers: { "content-type": "application/problem+json" } },
        ),
      ),
    );
    const err = (await getSite(SITE_ID).catch((e: unknown) => e)) as ApiError;
    expect(err.problem?.errors).toEqual([{ pointer: "/geometry", message: "ring is not closed" }]);
  });

  it("reads Retry-After from the header on a 429", async () => {
    server.use(
      http.get(
        `${ORIGIN}/api/sites/${SITE_ID}`,
        () => new HttpResponse(null, { status: 429, headers: { "retry-after": "7" } }),
      ),
    );
    const err = (await getSite(SITE_ID).catch((e: unknown) => e)) as ApiError;
    expect(err.status).toBe(429);
    expect(err.problem).toBeNull();
    expect(err.retryAfterSeconds).toBe(7);
  });

  it("still rejects when the error body is not JSON (a proxy 502 page)", async () => {
    server.use(
      http.get(
        `${ORIGIN}/api/sites/${SITE_ID}`,
        () =>
          new HttpResponse("<html>Bad Gateway</html>", {
            status: 502,
            headers: { "content-type": "text/html" },
          }),
      ),
    );
    const err = (await getSite(SITE_ID).catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(502);
    expect(err.problem).toBeNull();
    expect(err.code).toBeNull();
  });

  it("maps a network failure to kind 'network'", async () => {
    server.use(http.get(`${ORIGIN}/api/sites/${SITE_ID}`, () => HttpResponse.error()));
    const err = (await getSite(SITE_ID).catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.kind).toBe("network");
    expect(err.status).toBeNull();
  });

  it("maps an unreadable 2xx body to kind 'invalid_response'", async () => {
    server.use(
      http.get(
        `${ORIGIN}/api/sites/${SITE_ID}`,
        () =>
          new HttpResponse("{not json", {
            status: 200,
            headers: { "content-type": "application/json" },
          }),
      ),
    );
    const err = (await getSite(SITE_ID).catch((e: unknown) => e)) as ApiError;
    expect(err.kind).toBe("invalid_response");
    expect(err.status).toBe(200);
  });
});

/** Resolves when the handler has received the request; `aborted` resolves when it sees the abort. */
function hangingHandler(path: string) {
  let started!: () => void;
  let aborted!: () => void;
  const startedP = new Promise<void>((r) => (started = r));
  const abortedP = new Promise<void>((r) => (aborted = r));
  server.use(
    http.get(`${ORIGIN}${path}`, ({ request }) => {
      started();
      request.signal.addEventListener("abort", () => aborted());
      return new Promise<Response>(() => {});
    }),
  );
  return { startedP, abortedP };
}

const within = <T>(p: Promise<T>, ms = 3000) =>
  Promise.race([
    p,
    new Promise<never>((_, rej) => setTimeout(() => rej(new Error("timed out")), ms)),
  ]);

describe("cancellation", () => {
  it("forwards AbortSignal: the request is cancelled on the network and the abort is not an ApiError", async () => {
    const { startedP, abortedP } = hangingHandler(`/api/sites/${SITE_ID}`);
    const controller = new AbortController();
    const pending = getSite(SITE_ID, { signal: controller.signal }).catch((e: unknown) => e);
    await within(startedP);
    controller.abort();
    const err = await within(pending);
    expect(isAbortError(err)).toBe(true);
    expect(err).not.toBeInstanceOf(ApiError);
    await within(abortedP); // the server side observed the cancellation
  });
});

describe("TanStack Query integration with a generated query", () => {
  const newClient = () =>
    new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } });
  const observe = (client: QueryClient) =>
    new QueryObserver<unknown, Error>(
      client,
      getGetSiteQueryOptions(SITE_ID) as unknown as QueryObserverOptions<unknown, Error>,
    );
  const settled = (observer: QueryObserver<unknown, Error>) =>
    new Promise<ReturnType<typeof observer.getCurrentResult>>((resolve) => {
      const unsubscribe = observer.subscribe((result) => {
        if (result.status !== "pending") {
          unsubscribe();
          resolve(result);
        }
      });
    });

  it("a failed Fetch response puts the query into its error state", async () => {
    server.use(
      http.get(`${ORIGIN}/api/sites/${SITE_ID}`, () =>
        HttpResponse.json(problem(), {
          status: 404,
          headers: { "content-type": "application/problem+json" },
        }),
      ),
    );
    const observer = observe(newClient());
    const result = await within(settled(observer));
    expect(result.status).toBe("error");
    expect(result.error).toBeInstanceOf(ApiError);
    expect((result.error as unknown as ApiError).code).toBe("not_found");
  });

  it("a successful response puts the query into success", async () => {
    server.use(http.get(`${ORIGIN}/api/sites/${SITE_ID}`, () => HttpResponse.json(siteBody)));
    const observer = observe(newClient());
    const result = await within(settled(observer));
    expect(result.status).toBe("success");
  });

  it("cancelling the query aborts the in-flight network request", async () => {
    const { startedP, abortedP } = hangingHandler(`/api/sites/${SITE_ID}`);
    const client = newClient();
    const observer = observe(client);
    const unsubscribe = observer.subscribe(() => {});
    await within(startedP);
    await client.cancelQueries();
    await within(abortedP);
    unsubscribe();
  });
});
