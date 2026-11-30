import { setupServer } from "msw/node";
import { afterAll, afterEach, beforeAll, vi } from "vite-plus/test";
import { createMockBackend, type MockOptions } from "../mocks/backend";

export const ORIGIN = "http://sitewatch.test";

/**
 * Runs the same deterministic handlers the browser fixture mode uses inside a test file. Node's
 * fetch needs absolute URLs, so the app's same-origin `/api/...` paths are resolved against a test
 * origin; the production code path is unchanged. Unhandled requests fail the test.
 */
export function useMockBackend(options: MockOptions = {}) {
  const backend = createMockBackend(options);
  const server = setupServer(...backend.handlers);

  beforeAll(() => {
    server.listen({ onUnhandledFrame: "error" });
    const patchedFetch = globalThis.fetch;
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) =>
      patchedFetch(
        typeof input === "string" && input.startsWith("/") ? ORIGIN + input : input,
        init,
      ),
    );
  });
  afterEach(() => {
    server.resetHandlers();
    backend.reset();
  });
  afterAll(() => {
    server.close();
    vi.unstubAllGlobals();
  });

  return { backend, server };
}
