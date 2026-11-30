import type { Geometry, SiteCreate } from "../../generated/api";
import { CreateSiteBody } from "../../generated/zod";
import type { FieldIssue, ValidationResult } from "../../lib/api/validate";
import { validateInput } from "../../lib/api/validate";
import { bboxToPolygon, validateGeometry } from "../../lib/geo/geometry";

export type GeometryMode = "bbox" | "geojson";
export const BBOX_FIELDS = ["west", "south", "east", "north"] as const;
export type BboxField = (typeof BBOX_FIELDS)[number];

export interface SiteFormValues {
  name: string;
  description: string;
  mode: GeometryMode;
  bbox: Record<BboxField, string>;
  geojson: string;
}

export const emptySiteForm: SiteFormValues = {
  name: "",
  description: "",
  mode: "bbox",
  bbox: { west: "", south: "", east: "", north: "" },
  geojson: "",
};

/** The synthetic fixture site (fixtures/planet/sites.json "polygon-valid"). */
export const exampleSiteForm: SiteFormValues = {
  name: "Synthetic Site A",
  description: "",
  mode: "bbox",
  bbox: { west: "-93.305", south: "44.947", east: "-93.295", north: "44.953" },
  geojson: "",
};

/** Fake-mode outcome triggers (contracts/README.md "Fake data mode"): the exact site name. */
export const DEMO_OUTCOMES = [
  ["fake-outcome:empty-results", "Search finds no scenes"],
  ["fake-outcome:access-denied", "Search: imagery access denied"],
  ["fake-outcome:rate-limited", "Search: rate limited (Retry-After 2 s)"],
  ["fake-outcome:timeout", "Search: provider timeout"],
  ["fake-outcome:processing-failed", "Comparison fails: processing failed"],
  ["fake-outcome:render-denied", "Comparison fails: render denied"],
  ["fake-outcome:render-timeout", "Comparison fails: timeout after 3 attempts"],
  ["fake-outcome:render-rate-limited", "Comparison fails: rate limited after 3 attempts"],
] as const;

function parseBbox(
  values: Record<BboxField, string>,
): { geometry: Geometry } | { issues: FieldIssue[] } {
  const issues: FieldIssue[] = [];
  const numbers = {} as Record<BboxField, number>;
  for (const field of BBOX_FIELDS) {
    const text = values[field].trim();
    const value = text === "" ? Number.NaN : Number(text);
    if (!Number.isFinite(value)) {
      issues.push({ pointer: `/bbox/${field}`, message: `Enter a number for ${field}.` });
    } else {
      numbers[field] = value;
    }
  }
  if (issues.length > 0) return { issues };
  if (numbers.west >= numbers.east) {
    issues.push({ pointer: "/bbox/east", message: "East must be greater than west." });
  }
  if (numbers.south >= numbers.north) {
    issues.push({ pointer: "/bbox/north", message: "North must be greater than south." });
  }
  return issues.length > 0 ? { issues } : { geometry: bboxToPolygon(numbers) };
}

function parseGeoJson(text: string): { geometry: unknown } | { issues: FieldIssue[] } {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return { issues: [{ pointer: "/geometry", message: "The GeoJSON text is not valid JSON." }] };
  }
  // A pasted Feature is unwrapped to its geometry.
  if (
    typeof parsed === "object" &&
    parsed !== null &&
    (parsed as { type?: unknown }).type === "Feature"
  ) {
    parsed = (parsed as { geometry?: unknown }).geometry;
  }
  return { geometry: parsed };
}

/** Form values to a validated request body, or field issues keyed by JSON pointer. */
export function buildSiteRequest(values: SiteFormValues): ValidationResult<SiteCreate> {
  const issues: FieldIssue[] = [];
  const name = values.name.trim();
  if (name === "") issues.push({ pointer: "/name", message: "Name is required." });
  else if (name.length > 120)
    issues.push({ pointer: "/name", message: "Name must be at most 120 characters." });
  if (values.description.length > 1000) {
    issues.push({
      pointer: "/description",
      message: "Description must be at most 1000 characters.",
    });
  }

  let geometry: unknown;
  if (values.mode === "bbox") {
    const parsed = parseBbox(values.bbox);
    if ("issues" in parsed) issues.push(...parsed.issues);
    else geometry = parsed.geometry;
  } else if (values.geojson.trim() === "") {
    issues.push({ pointer: "/geometry", message: "Paste a GeoJSON Polygon or MultiPolygon." });
  } else {
    const parsed = parseGeoJson(values.geojson);
    if ("issues" in parsed) issues.push(...parsed.issues);
    else geometry = parsed.geometry;
  }
  if (geometry !== undefined) issues.push(...validateGeometry(geometry));
  if (issues.length > 0) return { ok: false, errors: issues };

  const body: Record<string, unknown> = { name, geometry };
  if (values.description.trim() !== "") body.description = values.description;
  // Last gate: the generated strict Zod schema for the request body.
  return validateInput(CreateSiteBody, body) as ValidationResult<SiteCreate>;
}

export interface GroupedIssues {
  name: string[];
  description: string[];
  geometry: string[];
  bbox: Partial<Record<BboxField, string>>;
  other: string[];
}

/** Maps pointers (client-side or from a server Problem) onto the form's fields. */
export function groupIssues(issues: readonly FieldIssue[]): GroupedIssues {
  const grouped: GroupedIssues = { name: [], description: [], geometry: [], bbox: {}, other: [] };
  for (const { pointer, message } of issues) {
    if (pointer === "/name") grouped.name.push(message);
    else if (pointer === "/description") grouped.description.push(message);
    else if (pointer.startsWith("/geometry")) {
      grouped.geometry.push(pointer === "/geometry" ? message : `${message} (${pointer})`);
    } else if (pointer.startsWith("/bbox/")) {
      grouped.bbox[pointer.slice(6) as BboxField] = message;
    } else {
      grouped.other.push(pointer ? `${pointer}: ${message}` : message);
    }
  }
  return grouped;
}
