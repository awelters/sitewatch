import { describe, expect, it } from "vite-plus/test";
import {
  CreateComparisonBody,
  CreateSiteBody,
  GetSiteResponse,
  SearchSiteScenesResponse,
} from "../../generated/zod";
import { ApiError } from "./fetcher";
import { parseResponse, validateInput } from "./validate";

const ring = [
  [-93.305, 44.947],
  [-93.295, 44.947],
  [-93.295, 44.953],
  [-93.305, 44.953],
  [-93.305, 44.947],
];
const polygon = { type: "Polygon", coordinates: [ring] };

describe("request validation with the generated Zod schemas", () => {
  it("accepts a valid Polygon body and omits an absent optional description", () => {
    const result = validateInput(CreateSiteBody, { name: "Synthetic Site A", geometry: polygon });
    expect(result.ok).toBe(true);
  });

  it("rejects a 3D position, a too-short ring and an empty name with JSON-Pointer issues", () => {
    const result = validateInput(CreateSiteBody, {
      name: "",
      geometry: {
        type: "Polygon",
        coordinates: [
          [
            [-93.3, 44.9, 250],
            [-93.2, 44.9],
            [-93.2, 45],
          ],
        ],
      },
    });
    expect(result.ok).toBe(false);
    if (result.ok) return;
    const pointers = result.errors.map((e) => e.pointer);
    expect(pointers).toContain("/name");
    expect(pointers.some((p) => p.startsWith("/geometry"))).toBe(true);
  });

  it("accepts an explicit null description (optional and nullable: same as omitting it)", () => {
    const result = validateInput(CreateSiteBody, {
      name: "x",
      description: null,
      geometry: polygon,
    });
    expect(result.ok).toBe(true);
  });

  it("rejects an unknown request property", () => {
    const result = validateInput(CreateSiteBody, { name: "x", owner: "y", geometry: polygon });
    expect(result.ok).toBe(false);
  });

  it("rejects an unknown geometry type", () => {
    const result = validateInput(CreateSiteBody, {
      name: "x",
      geometry: { type: "Point", coordinates: [0, 0] },
    });
    expect(result.ok).toBe(false);
  });

  it("requires UUIDs for a comparison request", () => {
    const good = {
      siteId: "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10",
      beforeSceneId: "0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01",
      afterSceneId: "0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f04",
    };
    expect(validateInput(CreateComparisonBody, good).ok).toBe(true);
    const bad = validateInput(CreateComparisonBody, { ...good, siteId: "not-a-uuid" });
    expect(bad.ok).toBe(false);
    if (!bad.ok) expect(bad.errors[0]?.pointer).toBe("/siteId");
  });
});

const site = {
  id: "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10",
  name: "Synthetic Site A",
  description: null,
  geometry: { type: "MultiPolygon", coordinates: [[ring]] },
  areaSquareMeters: 573400.5,
  createdAt: "2026-11-25T16:00:00Z",
  recentComparisons: [],
};

describe("response validation (explicit runtime check of server data)", () => {
  it("accepts a conforming response, including a null description and an empty collection", () => {
    const parsed = parseResponse(GetSiteResponse, { data: site });
    expect(parsed.description).toBeNull();
    expect(parsed.recentComparisons).toEqual([]);
  });

  it("rejects a response missing a required-nullable property (absent is not null)", () => {
    const { description: _omit, ...withoutDescription } = site;
    expect(() => parseResponse(GetSiteResponse, { data: withoutDescription })).toThrow(ApiError);
  });

  it("rejects a response whose timestamp has no timezone", () => {
    expect(() =>
      parseResponse(GetSiteResponse, { data: { ...site, createdAt: "2026-11-25T16:00:00" } }),
    ).toThrow(/did not match the API contract/);
  });

  it("rejects a negative area", () => {
    expect(() =>
      parseResponse(GetSiteResponse, { data: { ...site, areaSquareMeters: -1 } }),
    ).toThrow(ApiError);
  });

  it("surfaces the failing location and an 'invalid_response' kind", () => {
    try {
      parseResponse(GetSiteResponse, { data: { ...site, id: "nope" } });
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(ApiError);
      expect((error as ApiError).kind).toBe("invalid_response");
      expect((error as ApiError).message).toContain("/id");
    }
  });

  it("distinguishes unknown cloud cover (null) from a missing property", () => {
    const scene = {
      id: "0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01",
      provider: "synthetic",
      collection: "synthetic-demo",
      itemId: "synthetic-scene-0002",
      acquiredAt: "2022-06-14T17:10:00Z",
      cloudCoverPercent: null,
      footprint: { type: "MultiPolygon", coordinates: [[ring]] },
    };
    const body = {
      dataMode: "synthetic_demo",
      searchedAt: "2026-11-25T16:05:00Z",
      items: [scene],
      nextCursor: null,
    };
    expect(
      parseResponse(SearchSiteScenesResponse, { data: body }).items[0]?.cloudCoverPercent,
    ).toBeNull();
    const { cloudCoverPercent: _omit, ...missing } = scene;
    expect(() =>
      parseResponse(SearchSiteScenesResponse, { data: { ...body, items: [missing] } }),
    ).toThrow(ApiError);
  });
});
