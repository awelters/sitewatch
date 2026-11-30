import type { Geometry, MultiPolygon } from "../../generated/api";
import type { FieldIssue } from "../api/validate";

/**
 * Handwritten geographic checks that mirror the single definition in contracts/README.md. The
 * generated Zod schema covers structure (types, 4..1000 positions per ring, 2D, <=20 rings/polygons).
 * Everything JSON Schema cannot say lives here: finite numbers, longitude/latitude range, closed
 * rings, the antimeridian edge rule and the total position cap.
 *
 * Not checked on purpose: ring validity (self-intersection, holes outside the exterior) and the
 * 1 m2..10,000 km2 area window. Those are database CHECKs; the server answers 400 `/geometry`.
 */

export type Position = readonly [number, number];
export type Ring = readonly Position[];
export type PolygonCoordinates = readonly Ring[];
export type MultiPolygonCoordinates = readonly PolygonCoordinates[];

export const MAX_TOTAL_POSITIONS = 5000;
const MAX_ISSUES = 50;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** Validates an untrusted geometry value; every issue carries an RFC 6901 pointer under `base`. */
export function validateGeometry(value: unknown, base = "/geometry"): FieldIssue[] {
  const issues: FieldIssue[] = [];
  const add = (pointer: string, message: string) => {
    if (issues.length < MAX_ISSUES) issues.push({ pointer, message });
  };

  if (!isRecord(value)) {
    add(base, "Geometry must be a GeoJSON Polygon or MultiPolygon object.");
    return issues;
  }
  if (value.type !== "Polygon" && value.type !== "MultiPolygon") {
    add(`${base}/type`, 'Geometry type must be "Polygon" or "MultiPolygon".');
    return issues;
  }
  const coordinates = value.coordinates;
  if (!Array.isArray(coordinates) || coordinates.length === 0) {
    add(`${base}/coordinates`, "Coordinates must be a non-empty array.");
    return issues;
  }

  const polygons: { pointer: string; rings: unknown }[] =
    value.type === "Polygon"
      ? [{ pointer: `${base}/coordinates`, rings: coordinates }]
      : coordinates.map((rings: unknown, i: number) => ({
          pointer: `${base}/coordinates/${i}`,
          rings,
        }));
  if (value.type === "MultiPolygon" && coordinates.length > 20) {
    add(`${base}/coordinates`, "A MultiPolygon has at most 20 polygons.");
  }

  let total = 0;
  for (const polygon of polygons) {
    if (!Array.isArray(polygon.rings) || polygon.rings.length === 0) {
      add(polygon.pointer, "A polygon needs at least one ring.");
      continue;
    }
    if (polygon.rings.length > 20) add(polygon.pointer, "A polygon has at most 20 rings.");
    polygon.rings.forEach((ring: unknown, r: number) => {
      const ringPointer = `${polygon.pointer}/${r}`;
      if (!Array.isArray(ring)) {
        add(ringPointer, "A ring must be an array of positions.");
        return;
      }
      total += ring.length;
      checkRing(ring, ringPointer, add);
    });
  }
  if (total > MAX_TOTAL_POSITIONS) {
    add(base, `A geometry has at most ${MAX_TOTAL_POSITIONS} positions in total (found ${total}).`);
  }
  return issues;
}

function checkRing(ring: unknown[], pointer: string, add: (p: string, m: string) => void) {
  if (ring.length < 4) add(pointer, "A ring needs at least 4 positions.");
  if (ring.length > 1000) add(pointer, "A ring has at most 1000 positions.");

  let wellFormed = true;
  ring.forEach((position, i) => {
    const at = `${pointer}/${i}`;
    if (!Array.isArray(position) || position.length !== 2) {
      wellFormed = false;
      add(at, "A position is exactly [longitude, latitude] (no altitude).");
      return;
    }
    const [lon, lat] = position as unknown[];
    if (typeof lon !== "number" || typeof lat !== "number" || !Number.isFinite(lon + lat)) {
      wellFormed = false;
      add(at, "Longitude and latitude must be finite numbers.");
      return;
    }
    if (lon < -180 || lon > 180) add(at, "Longitude must be between -180 and 180.");
    if (lat < -90 || lat > 90) add(at, "Latitude must be between -90 and 90.");
  });
  if (!wellFormed || ring.length === 0) return;

  const first = ring[0] as Position;
  const last = ring[ring.length - 1] as Position;
  if (first[0] !== last[0] || first[1] !== last[1]) {
    add(pointer, "Ring is not closed: the last position must equal the first.");
  }
  for (let i = 1; i < ring.length; i += 1) {
    const a = ring[i - 1] as Position;
    const b = ring[i] as Position;
    if (Math.abs(b[0] - a[0]) > 180) {
      add(
        `${pointer}/${i}`,
        "This edge spans more than 180 degrees of longitude; antimeridian-crossing shapes are not supported.",
      );
      break;
    }
  }
}

/** Both site geometries and scene footprints, as a list of polygons. */
export function multiPolygonCoordinates(
  geometry: Geometry | MultiPolygon,
): MultiPolygonCoordinates {
  return (geometry.type === "Polygon"
    ? [geometry.coordinates]
    : geometry.coordinates) as unknown as MultiPolygonCoordinates;
}

export function countPositions(geometry: Geometry | MultiPolygon): number {
  return multiPolygonCoordinates(geometry).reduce(
    (sum, polygon) => sum + polygon.reduce((s, ring) => s + ring.length, 0),
    0,
  );
}

export interface Bbox {
  west: number;
  south: number;
  east: number;
  north: number;
}

export function bboxOf(polygons: MultiPolygonCoordinates): Bbox | null {
  let box: Bbox | null = null;
  for (const polygon of polygons) {
    for (const ring of polygon) {
      for (const [lon, lat] of ring) {
        box = box
          ? {
              west: Math.min(box.west, lon),
              south: Math.min(box.south, lat),
              east: Math.max(box.east, lon),
              north: Math.max(box.north, lat),
            }
          : { west: lon, south: lat, east: lon, north: lat };
      }
    }
  }
  return box;
}

export function bboxToPolygon(box: Bbox): Geometry {
  const { west, south, east, north } = box;
  return {
    type: "Polygon",
    coordinates: [
      [
        [west, south],
        [east, south],
        [east, north],
        [west, north],
        [west, south],
      ],
    ],
  } as Geometry;
}

function inRing(lon: number, lat: number, ring: Ring): boolean {
  let inside = false;
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i, i += 1) {
    const [xi, yi] = ring[i];
    const [xj, yj] = ring[j];
    if (yi > lat !== yj > lat && lon < ((xj - xi) * (lat - yi)) / (yj - yi) + xi) inside = !inside;
  }
  return inside;
}

function inPolygons(lon: number, lat: number, polygons: MultiPolygonCoordinates): boolean {
  return polygons.some(
    ([exterior, ...holes]) =>
      exterior !== undefined &&
      inRing(lon, lat, exterior) &&
      !holes.some((hole) => inRing(lon, lat, hole)),
  );
}

const GRID = 24;

/**
 * Estimated share (0..1) of the site's area that the scene footprint covers, from a regular
 * GRID x GRID sample over the site's bounding box. It is a geometric estimate, deterministic, and
 * says nothing about clouds. Returns `null` when no sample falls inside a very thin site.
 */
export function footprintCoverage(
  site: MultiPolygonCoordinates,
  footprint: MultiPolygonCoordinates,
): number | null {
  const box = bboxOf(site);
  if (!box) return null;
  let inSite = 0;
  let covered = 0;
  for (let x = 0; x < GRID; x += 1) {
    for (let y = 0; y < GRID; y += 1) {
      const lon = box.west + ((x + 0.5) / GRID) * (box.east - box.west);
      const lat = box.south + ((y + 0.5) / GRID) * (box.north - box.south);
      if (!inPolygons(lon, lat, site)) continue;
      inSite += 1;
      if (inPolygons(lon, lat, footprint)) covered += 1;
    }
  }
  return inSite === 0 ? null : covered / inSite;
}
