import { describe, expect, it } from "vite-plus/test";
import { buildSiteRequest, emptySiteForm, exampleSiteForm, groupIssues } from "./siteForm";

describe("buildSiteRequest", () => {
  it("builds a Polygon body from a bounding box and omits an empty description", () => {
    const result = buildSiteRequest(exampleSiteForm);
    expect(result.ok).toBe(true);
    if (result.ok) {
      expect(result.data).toEqual({
        name: "Synthetic Site A",
        geometry: {
          type: "Polygon",
          coordinates: [
            [
              [-93.305, 44.947],
              [-93.295, 44.947],
              [-93.295, 44.953],
              [-93.305, 44.953],
              [-93.305, 44.947],
            ],
          ],
        },
      });
    }
  });

  it("reports missing fields with pointers the form can place", () => {
    const result = buildSiteRequest(emptySiteForm);
    expect(result.ok).toBe(false);
    if (!result.ok) {
      const grouped = groupIssues(result.errors);
      expect(grouped.name).toEqual(["Name is required."]);
      expect(Object.keys(grouped.bbox)).toEqual(["west", "south", "east", "north"]);
    }
  });

  it("accepts pasted GeoJSON, unwraps a Feature, and rejects invalid JSON", () => {
    const geometry = {
      type: "Polygon",
      coordinates: [
        [
          [0, 0],
          [1, 0],
          [1, 1],
          [0, 0],
        ],
      ],
    };
    const form = { ...emptySiteForm, name: "Pasted", mode: "geojson" as const };
    expect(
      buildSiteRequest({ ...form, geojson: JSON.stringify({ type: "Feature", geometry }) }).ok,
    ).toBe(true);
    const bad = buildSiteRequest({ ...form, geojson: "{not json" });
    expect(bad.ok).toBe(false);
    if (!bad.ok)
      expect(bad.errors[0]).toEqual({
        pointer: "/geometry",
        message: "The GeoJSON text is not valid JSON.",
      });
  });

  it("groups server pointers under the geometry field with their location", () => {
    const grouped = groupIssues([
      { pointer: "/geometry", message: "ring crosses itself" },
      { pointer: "/geometry/coordinates/0/2", message: "bad vertex" },
    ]);
    expect(grouped.geometry).toEqual([
      "ring crosses itself",
      "bad vertex (/geometry/coordinates/0/2)",
    ]);
  });
});
