// Deterministic data for the mock backend, taken from the repository fixtures (fixtures/planet).
// Nothing here is random and nothing here is Planet data or satellite imagery.
import scene1 from "../../../../fixtures/planet/images/scene-0001.png?inline";
import scene2 from "../../../../fixtures/planet/images/scene-0002.png?inline";
import scene3 from "../../../../fixtures/planet/images/scene-0003.png?inline";
import scene4 from "../../../../fixtures/planet/images/scene-0004.png?inline";
import scene5 from "../../../../fixtures/planet/images/scene-0005.png?inline";
import scene6 from "../../../../fixtures/planet/images/scene-0006.png?inline";
import scenesFile from "../../../../fixtures/planet/scenes.json";
import sitesFile from "../../../../fixtures/planet/sites.json";
import type { Geometry, MultiPolygon, Scene } from "../generated/api";

export const ATTRIBUTION = scenesFile.attribution;
export const LICENSE = scenesFile.license;
export const PROVIDER = scenesFile.provider;
export const COLLECTION = scenesFile.collection;

const [west, south, east, north] = scenesFile.image_bounds_wgs84;
export const IMAGE_BOUNDS = { west, south, east, north };

/** Fixture ids are v4-shaped UUIDs so they satisfy the contract's `format: uuid`. */
export function mkId(kind: number, n: number): string {
  return `${kind.toString(16).padStart(8, "0")}-0000-4000-8000-${n.toString(16).padStart(12, "0")}`;
}

function decodeDataUrl(dataUrl: string): Uint8Array {
  const binary = atob(dataUrl.slice(dataUrl.indexOf(",") + 1));
  return Uint8Array.from(binary, (char) => char.charCodeAt(0));
}

const dataUrls = [scene1, scene2, scene3, scene4, scene5, scene6];

export interface FixtureScene {
  scene: Scene;
  png: Uint8Array;
}

/** `synthetic-scene-0001`.. in acquisition order, ids as in the contract examples (0002 -> ...1f01). */
export const fixtureScenes: FixtureScene[] = scenesFile.scenes.map((s, index) => ({
  scene: {
    id: `0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f0${index}`,
    provider: PROVIDER,
    collection: COLLECTION,
    itemId: s.id,
    acquiredAt: s.acquired_at,
    cloudCoverPercent: s.cloud_cover_percent,
    footprint: { type: "MultiPolygon", coordinates: [s.footprint.coordinates] } as MultiPolygon,
  },
  png: decodeDataUrl(dataUrls[index]),
}));

export interface FixtureSite {
  id: string;
  name: string;
  description: string | null;
  geometry: Geometry;
}

const siteA = sitesFile.sites.find((s) => s.id === "polygon-valid")!;
const siteB = sitesFile.sites.find((s) => s.id === "multipolygon-with-hole")!;

export const SEED_SITE_A_ID = "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10";

/** Fake-mode outcome triggers plus one mock-only trigger for a missing artifact. */
export const OUTCOME_NAMES = [
  "fake-outcome:access-denied",
  "fake-outcome:rate-limited",
  "fake-outcome:timeout",
  "fake-outcome:empty-results",
  "fake-outcome:processing-failed",
  "fake-outcome:render-denied",
  "fake-outcome:render-timeout",
  "fake-outcome:render-rate-limited",
  "fake-outcome:missing-artifacts",
] as const;

export const seedSites: FixtureSite[] = [
  {
    id: SEED_SITE_A_ID,
    name: siteA.name,
    description: "Fixture site that intersects all six synthetic scenes.",
    geometry: siteA.geometry as Geometry,
  },
  {
    id: "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e11",
    name: siteB.name,
    description: "Fixture site that no synthetic scene covers (search returns no results).",
    geometry: siteB.geometry as Geometry,
  },
  ...OUTCOME_NAMES.map((name, index) => ({
    id: mkId(0x7b1f0c52, 0x20 + index),
    name,
    description: "Triggers a deterministic provider outcome.",
    geometry: siteA.geometry as Geometry,
  })),
];
