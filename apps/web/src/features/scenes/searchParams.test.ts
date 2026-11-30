import { describe, expect, it } from "vite-plus/test";
import { requestFromFilters } from "./searchParams";

const base = { start: "2022-05-01", end: "2022-10-31", maxCloud: "", limit: "20" };

describe("requestFromFilters", () => {
  it("turns whole UTC days into RFC 3339 instants and omits an empty cloud filter", () => {
    const result = requestFromFilters(base);
    expect(result).toEqual({
      ok: true,
      request: { startTime: "2022-05-01T00:00:00Z", endTime: "2022-10-31T23:59:59Z", limit: 20 },
    });
  });

  it("keeps a numeric cloud filter, including 0", () => {
    const result = requestFromFilters({ ...base, maxCloud: "0" });
    expect(result.ok && result.request.maxCloudCover).toBe(0);
  });

  it("rejects reversed, over-long and malformed input with a message per field", () => {
    expect(requestFromFilters({ ...base, start: "2022-10-31", end: "2022-05-01" })).toMatchObject({
      ok: false,
      errors: { end: expect.stringMatching(/after the start/) },
    });
    expect(requestFromFilters({ ...base, start: "2020-01-01" })).toMatchObject({
      ok: false,
      errors: { end: expect.stringMatching(/366 days/) },
    });
    expect(requestFromFilters({ ...base, start: "2022-02-31" })).toMatchObject({ ok: false });
    expect(requestFromFilters({ ...base, maxCloud: "101", limit: "0" })).toMatchObject({
      ok: false,
      errors: { maxCloud: expect.any(String), limit: expect.any(String) },
    });
  });
});
