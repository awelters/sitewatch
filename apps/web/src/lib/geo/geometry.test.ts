import { describe, expect, it } from "vite-plus/test";
import { bboxToPolygon, footprintCoverage, validateGeometry } from "./geometry";

const ring = (...points: [number, number][]) => [...points, points[0]];
const square = ring([-93.305, 44.947], [-93.295, 44.947], [-93.295, 44.953], [-93.305, 44.953]);
const polygon = (coordinates: unknown) => ({ type: "Polygon", coordinates });

const pointers = (value: unknown) => validateGeometry(value).map((issue) => issue.pointer);

describe("validateGeometry (mirrors contracts/README.md)", () => {
  it("accepts a closed Polygon and a MultiPolygon with a hole", () => {
    expect(validateGeometry(polygon([square]))).toEqual([]);
    const hole = ring([-93.302, 44.949], [-93.298, 44.949], [-93.298, 44.951], [-93.302, 44.951]);
    expect(validateGeometry({ type: "MultiPolygon", coordinates: [[square, hole]] })).toEqual([]);
  });

  it("rejects an unclosed ring at the ring pointer", () => {
    expect(pointers(polygon([square.slice(0, 4)]))).toEqual(["/geometry/coordinates/0"]);
    expect(validateGeometry(polygon([square.slice(0, 4)]))[0].message).toMatch(/not closed/);
  });

  it("rejects longitude and latitude outside range but accepts the bounds themselves", () => {
    expect(pointers(polygon([ring([190, 10], [191, 10], [191, 11], [190, 11])]))).toContain(
      "/geometry/coordinates/0/0",
    );
    expect(pointers(polygon([ring([0, 91], [1, 91], [1, 92], [0, 92])]))).toContain(
      "/geometry/coordinates/0/0",
    );
    expect(validateGeometry(polygon([ring([179, 89], [180, 89], [180, 90], [179, 90])]))).toEqual(
      [],
    );
  });

  it("rejects an edge spanning more than 180 degrees of longitude but allows exactly 180", () => {
    const crossing = polygon([ring([179.5, 10], [-179.5, 10], [-179.5, 11], [179.5, 11])]);
    expect(validateGeometry(crossing).some((i) => /antimeridian/.test(i.message))).toBe(true);
    expect(validateGeometry(polygon([ring([-90, 0], [90, 0], [90, 10], [-90, 10])]))).toEqual([]);
  });

  it("rejects non-finite numbers, 3D positions and non-polygon types", () => {
    expect(validateGeometry(polygon([ring([Number.NaN, 1], [1, 1], [1, 2], [0, 2])]))).not.toEqual(
      [],
    );
    expect(
      validateGeometry(
        polygon([
          [
            [0, 0, 5],
            [1, 0, 5],
            [1, 1, 5],
            [0, 0, 5],
          ],
        ]),
      )[0].message,
    ).toMatch(/no altitude/);
    expect(pointers({ type: "Point", coordinates: [0, 0] })).toEqual(["/geometry/type"]);
    expect(pointers(null)).toEqual(["/geometry"]);
  });

  it("rejects more than 5,000 positions in total", () => {
    const many = (n: number) =>
      ring(
        ...Array.from({ length: n }, (_, i): [number, number] => [i * 0.0001, (i % 2) * 0.0001]),
      );
    const geometry = {
      type: "MultiPolygon",
      coordinates: [[many(999)], [many(999)], [many(999)], [many(999)], [many(999)], [many(999)]],
    };
    expect(
      validateGeometry(geometry).some((i) => i.pointer === "/geometry" && /5000/.test(i.message)),
    ).toBe(true);
  });
});

describe("footprintCoverage", () => {
  const site = [[square]] as const;

  it("is full when the footprint contains the site and zero when disjoint", () => {
    const big = ring([-93.31, 44.94], [-93.29, 44.94], [-93.29, 44.96], [-93.31, 44.96]);
    expect(footprintCoverage(site, [[big]])).toBe(1);
    const far = ring([10, 10], [11, 10], [11, 11], [10, 11]);
    expect(footprintCoverage(site, [[far]])).toBe(0);
  });

  it("is partial when the footprint covers half the site", () => {
    const half = ring([-93.31, 44.94], [-93.3, 44.94], [-93.3, 44.96], [-93.31, 44.96]);
    expect(footprintCoverage(site, [[half]])).toBeCloseTo(0.5, 1);
  });

  it("builds a closed bounding-box polygon", () => {
    const box = bboxToPolygon({ west: 1, south: 2, east: 3, north: 4 });
    expect(validateGeometry(box)).toEqual([]);
  });
});
