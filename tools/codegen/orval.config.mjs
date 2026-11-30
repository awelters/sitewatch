// Orval 8.49.0: the single web client generator (Fetch + TanStack Query + MSW), plus a separate Zod
// target. Run from the repository root via scripts/codegen; paths are relative to this file.
//
// - The input is the BUNDLED contract (contracts/api/dist/openapi.yaml).
// - Every call goes through the handwritten mutator `apiFetch`, which rejects non-2xx responses,
//   forwards AbortSignal and handles empty bodies (see apps/web/src/lib/api/fetcher.ts).
// - MSW handlers and Faker factories use the examples declared in the contract (useExamples), so
//   they are seeded from the spec rather than unconstrained random data.
export default {
  api: {
    input: { target: "../../contracts/api/dist/openapi.yaml" },
    output: {
      mode: "single",
      target: "../../apps/web/src/generated/api.ts",
      client: "react-query",
      httpClient: "fetch",
      baseUrl: "/api",
      // Lets Orval detect the installed @tanstack/react-query major (v5) instead of assuming v4.
      packageJson: "../../apps/web/package.json",
      clean: false,
      mock: {
        // Handlers and factories are seeded from the examples in the contract (useExamples), not
        // from unconstrained random data. Hand-written scenario handlers belong to the web task.
        generators: [
          { type: "msw", useExamples: true },
          { type: "faker", useExamples: true },
        ],
      },
      override: {
        mutator: { path: "../../apps/web/src/lib/api/fetcher.ts", name: "apiFetch" },
      },
    },
  },
  zod: {
    input: { target: "../../contracts/api/dist/openapi.yaml" },
    output: {
      mode: "single",
      client: "zod",
      target: "../../apps/web/src/generated/zod.ts",
      clean: false,
      override: {
        zod: {
          // Request bodies reject unknown properties (additionalProperties is false in the
          // contract); responses stay lenient so a newer server does not break an older client.
          strict: { body: true },
          // Inputs accept any RFC 3339 offset (servers normalize to UTC); outputs always use Z.
          dateTimeOptions: { offset: true },
        },
      },
    },
  },
};
