import { delay, http, HttpResponse, type HttpHandler } from "msw";
import type {
  Artifact,
  Comparison,
  ComparisonSummary,
  Geometry,
  Job,
  JobFailure,
  MultiPolygon,
  Problem,
  ProblemCode,
  Review,
  ReviewDecision,
  Scene,
  Site,
  SiteDetail,
} from "../generated/api";
import {
  bboxOf,
  multiPolygonCoordinates,
  validateGeometry,
  type MultiPolygonCoordinates,
  type Ring,
} from "../lib/geo/geometry";
import {
  ATTRIBUTION,
  COLLECTION,
  IMAGE_BOUNDS,
  LICENSE,
  PROVIDER,
  fixtureScenes,
  mkId,
  seedSites,
  SEED_SITE_A_ID,
} from "./fixtures";
import { sha256Hex } from "./sha256";

/**
 * Deterministic in-memory implementation of the SiteWatch API for the browser (fixture mode) and
 * for tests. It follows contracts/README.md: the same pointer rules, the same fake-mode triggers
 * (exact site name), the same idempotency protocol and review paging. Everything is a pure
 * function of the requests received: a counter-driven clock, counter-driven ids and job
 * progress driven by the number of times a job has been polled. No randomness, no real time.
 */

export interface RecordedRequest {
  method: string;
  path: string;
  idempotencyKey: string | null;
  body: unknown;
}

export interface MockOptions {
  /** Artificial latency per response, so progress states are visible in the browser. */
  delayMs?: number;
}

type Outcome =
  | "ok"
  | "access-denied"
  | "rate-limited"
  | "timeout"
  | "empty-results"
  | "processing-failed"
  | "render-denied"
  | "render-timeout"
  | "render-rate-limited"
  | "missing-artifacts";

interface SiteRecord {
  id: string;
  name: string;
  description: string | null;
  geometry: Geometry;
  areaSquareMeters: number;
  createdAt: string;
}

interface ComparisonRecord {
  id: string;
  number: number;
  siteId: string;
  jobId: string;
  beforeIndex: number;
  afterIndex: number;
  outcome: Outcome;
  createdAt: string;
  artifactIds: { before: string; after: string };
}

interface JobRecord {
  id: string;
  comparisonId: string;
  createdAt: string;
  outcome: Outcome;
  polls: number;
}

interface ReviewRecord extends Review {
  seq: number;
}

const BASE_TIME = Date.parse("2026-11-25T16:30:00Z");
const SEARCHED_AT = "2026-11-25T16:05:00Z";
const MAX_ATTEMPTS = 3;

const titles: Record<ProblemCode, string> = {
  validation_failed: "Validation failed",
  not_found: "Not found",
  conflict: "Conflict",
  idempotency_conflict: "Idempotency key reused with a different request",
  upstream_denied: "Imagery access denied",
  upstream_rate_limited: "Imagery provider rate limited",
  upstream_timeout: "Imagery provider timed out",
  upstream_unavailable: "Imagery provider unavailable",
  unavailable: "Service unavailable",
  internal_error: "Internal error",
};

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;
const IDEMPOTENCY_KEY = /^[A-Za-z0-9._~-]{8,128}$/;
const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/i;

function problemResponse(
  status: number,
  code: ProblemCode,
  extra: {
    detail?: string;
    errors?: { pointer: string; message: string }[];
    retryAfterSeconds?: number;
  } = {},
  requestId = "mock-request-0001",
): Response {
  const body: Problem = {
    type: "about:blank",
    title: titles[code],
    status,
    code,
    requestId,
    ...(extra.detail ? { detail: extra.detail } : {}),
    ...(extra.errors ? { errors: extra.errors } : {}),
    ...(extra.retryAfterSeconds !== undefined
      ? { retryAfterSeconds: extra.retryAfterSeconds }
      : {}),
  };
  const headers: Record<string, string> = { "Content-Type": "application/problem+json" };
  if (extra.retryAfterSeconds !== undefined)
    headers["Retry-After"] = String(extra.retryAfterSeconds);
  return new Response(JSON.stringify(body), { status, headers });
}

const invalid = (pointer: string, message: string) =>
  problemResponse(400, "validation_failed", { errors: [{ pointer, message }] });

const notFound = (what: string) =>
  problemResponse(404, "not_found", { detail: `${what} was not found.` });

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function iso(ms: number): string {
  return new Date(ms).toISOString().replace(".000Z", "Z");
}

function outcomeOf(siteName: string): Outcome {
  const match = /^fake-outcome:(.+)$/.exec(siteName);
  const id = match?.[1];
  const known: Outcome[] = [
    "access-denied",
    "rate-limited",
    "timeout",
    "empty-results",
    "processing-failed",
    "render-denied",
    "render-timeout",
    "render-rate-limited",
    "missing-artifacts",
  ];
  return known.find((o) => o === id) ?? "ok";
}

// ---- geometry helpers used only by the mock server (database CHECK equivalents) ----

function ringArea(ring: Ring, meanLat: number): number {
  const kx = 111_320 * Math.cos((meanLat * Math.PI) / 180);
  const ky = 110_574;
  let sum = 0;
  for (let i = 1; i < ring.length; i += 1) {
    const [x1, y1] = ring[i - 1];
    const [x2, y2] = ring[i];
    sum += x1 * kx * (y2 * ky) - x2 * kx * (y1 * ky);
  }
  return Math.abs(sum) / 2;
}

export function approxAreaSquareMeters(polygons: MultiPolygonCoordinates): number {
  const box = bboxOf(polygons);
  const meanLat = box ? (box.north + box.south) / 2 : 0;
  return polygons.reduce((total, [exterior, ...holes]) => {
    if (!exterior) return total;
    return (
      total +
      ringArea(exterior, meanLat) -
      holes.reduce((h, hole) => h + ringArea(hole, meanLat), 0)
    );
  }, 0);
}

function orientation(a: readonly number[], b: readonly number[], c: readonly number[]): number {
  return Math.sign((b[0] - a[0]) * (c[1] - a[1]) - (b[1] - a[1]) * (c[0] - a[0]));
}

export function ringSelfIntersects(ring: Ring): boolean {
  const segments = ring.length - 1;
  for (let i = 0; i < segments; i += 1) {
    for (let j = i + 2; j < segments; j += 1) {
      if (i === 0 && j === segments - 1) continue;
      const [a, b, c, d] = [ring[i], ring[i + 1], ring[j], ring[j + 1]];
      if (
        orientation(a, b, c) !== orientation(a, b, d) &&
        orientation(c, d, a) !== orientation(c, d, b)
      ) {
        return true;
      }
    }
  }
  return false;
}

function bboxesIntersect(a: MultiPolygonCoordinates, b: MultiPolygonCoordinates): boolean {
  const boxA = bboxOf(a);
  const boxB = bboxOf(b);
  if (!boxA || !boxB) return false;
  return (
    boxA.west <= boxB.east &&
    boxB.west <= boxA.east &&
    boxA.south <= boxB.north &&
    boxB.south <= boxA.north
  );
}

// ---- job progression (deterministic by poll count) ----

interface Step {
  state: Job["state"];
  attempts: number;
}

const q = (attempts: number): Step => ({ state: "queued", attempts });
const r = (attempts: number): Step => ({ state: "running", attempts });

function stepsFor(outcome: Outcome): Step[] {
  switch (outcome) {
    case "processing-failed":
    case "render-denied":
      return [q(0), r(1), { state: "failed", attempts: 1 }];
    case "render-timeout":
    case "render-rate-limited":
      return [q(0), r(1), q(1), r(2), q(2), r(3), { state: "failed", attempts: 3 }];
    default:
      return [q(0), r(1), { state: "succeeded", attempts: 1 }];
  }
}

function failureFor(outcome: Outcome): JobFailure | null {
  switch (outcome) {
    case "processing-failed":
      return {
        code: "processing_failed",
        message: "The images could not be processed.",
        retryable: false,
      };
    case "render-denied":
      return {
        code: "upstream_denied",
        message: "The imagery provider denied access to this imagery.",
        retryable: false,
      };
    case "render-timeout":
      return {
        code: "upstream_timeout",
        message: "The imagery provider did not answer in time after 3 attempts.",
        retryable: true,
      };
    case "render-rate-limited":
      return {
        code: "upstream_rate_limited",
        message: "The imagery provider kept rate limiting the render after 3 attempts.",
        retryable: true,
      };
    default:
      return null;
  }
}

function jobView(job: JobRecord): Job {
  const steps = stepsFor(job.outcome);
  const index = Math.min(Math.max(job.polls, 1), steps.length) - 1;
  const step = steps[index];
  const created = Date.parse(job.createdAt);
  const at = (seconds: number) => iso(created + seconds * 1000);
  const terminal = step.state === "succeeded" || step.state === "failed";
  return {
    id: job.id,
    comparisonId: job.comparisonId,
    state: step.state,
    attempts: step.attempts,
    maxAttempts: MAX_ATTEMPTS,
    createdAt: job.createdAt,
    updatedAt: at(index),
    startedAt: step.attempts > 0 ? at(1) : null,
    finishedAt: terminal ? at(index) : null,
    nextAttemptAt: step.state === "queued" ? at(index + 1) : null,
    failure: step.state === "failed" ? failureFor(job.outcome) : null,
    comparisonUrl: step.state === "succeeded" ? `/comparisons/${job.comparisonId}` : null,
  };
}

// ---- state ----

interface State {
  tick: number;
  sites: SiteRecord[];
  knownScenes: Set<string>;
  comparisons: Map<string, ComparisonRecord>;
  jobs: Map<string, JobRecord>;
  keys: Map<string, { hash: string; comparisonId: string }>;
  reviews: Map<string, ReviewRecord[]>;
  comparisonCount: number;
  reviewCount: number;
}

const SEED_COMPARISON_ID = "9c8f7e6d-5b4a-4c3d-8e2f-1a0b9c8d7e6f";
const SEED_JOB_ID = "5d0d2d9e-1f0b-4f0e-8b1e-2a6f3c4d5e60";
const SEED_ARTIFACTS = {
  before: "3f2a1b0c-9d8e-4f7a-8b6c-5d4e3f2a1b0c",
  after: "4a3b2c1d-0e9f-4a8b-9c7d-6e5f4a3b2c1d",
};
export const SEED_REVIEW_TOTAL = 23;

function initialState(): State {
  const decisions: ReviewDecision[] = ["uncertain", "no_change", "change_observed"];
  const state: State = {
    tick: 0,
    sites: seedSites.map((site, index) => ({
      ...site,
      areaSquareMeters: approxAreaSquareMeters(multiPolygonCoordinates(site.geometry)),
      createdAt: iso(Date.parse("2026-11-25T16:00:00Z") - index * 60_000),
    })),
    knownScenes: new Set(),
    comparisons: new Map(),
    jobs: new Map(),
    keys: new Map(),
    reviews: new Map(),
    comparisonCount: 1,
    reviewCount: SEED_REVIEW_TOTAL,
  };
  state.comparisons.set(SEED_COMPARISON_ID, {
    id: SEED_COMPARISON_ID,
    number: 1,
    siteId: SEED_SITE_A_ID,
    jobId: SEED_JOB_ID,
    beforeIndex: 1,
    afterIndex: 4,
    outcome: "ok",
    createdAt: "2026-11-25T16:10:00Z",
    artifactIds: SEED_ARTIFACTS,
  });
  state.jobs.set(SEED_JOB_ID, {
    id: SEED_JOB_ID,
    comparisonId: SEED_COMPARISON_ID,
    createdAt: "2026-11-25T16:10:00Z",
    outcome: "ok",
    polls: 99,
  });
  state.reviews.set(
    SEED_COMPARISON_ID,
    Array.from({ length: SEED_REVIEW_TOTAL }, (_, i) => {
      const seq = i + 1;
      return {
        seq,
        id: mkId(0x1a2b3c4d, seq),
        comparisonId: SEED_COMPARISON_ID,
        decision: decisions[i % 3],
        note: seq % 4 === 0 ? null : `Seeded review ${seq}`,
        actorLabel: "local-demo-user",
        createdAt: iso(Date.parse("2026-11-25T16:20:00Z") + seq * 60_000),
      };
    }),
  );
  return state;
}

// ---- cursors: opaque to clients, bound to the query that produced them ----

function encodeCursor(payload: unknown): string {
  return btoa(JSON.stringify(payload));
}

function decodeCursor(cursor: string): unknown {
  try {
    return JSON.parse(atob(cursor));
  } catch {
    return null;
  }
}

function parseLimit(raw: string | null, max: number, fallback: number): number | null {
  if (raw === null) return fallback;
  const value = Number(raw);
  return Number.isInteger(value) && value >= 1 && value <= max ? value : null;
}

export function createMockBackend(options: MockOptions = {}) {
  let state = initialState();
  const requests: RecordedRequest[] = [];

  const now = () => iso(BASE_TIME + state.tick++ * 1000);

  const siteView = (site: SiteRecord): Site => ({
    id: site.id,
    name: site.name,
    description: site.description,
    geometry: site.geometry,
    areaSquareMeters: site.areaSquareMeters,
    createdAt: site.createdAt,
  });

  const summaryOf = (c: ComparisonRecord): ComparisonSummary => ({
    id: c.id,
    siteId: c.siteId,
    jobId: c.jobId,
    dataMode: "synthetic_demo",
    beforeAcquiredAt: fixtureScenes[c.beforeIndex].scene.acquiredAt,
    afterAcquiredAt: fixtureScenes[c.afterIndex].scene.acquiredAt,
    createdAt: c.createdAt,
  });

  const jobSucceeded = (c: ComparisonRecord) => {
    const job = state.jobs.get(c.jobId);
    return job !== undefined && jobView(job).state === "succeeded";
  };

  const comparisonView = (c: ComparisonRecord): Comparison => {
    const done = jobSucceeded(c);
    const before = fixtureScenes[c.beforeIndex];
    const after = fixtureScenes[c.afterIndex];
    const artifact = (role: "before" | "after", index: number): Artifact => ({
      id: c.artifactIds[role],
      role,
      url: `/artifacts/${c.artifactIds[role]}`,
      mediaType: "image/png",
      width: 128,
      height: 128,
      crs: "EPSG:4326",
      bounds: IMAGE_BOUNDS,
      sha256: sha256Hex(fixtureScenes[index].png),
      acquiredAt: fixtureScenes[index].scene.acquiredAt,
    });
    const history = [...(state.reviews.get(c.id) ?? [])].reverse();
    const job = state.jobs.get(c.jobId);
    return {
      id: c.id,
      siteId: c.siteId,
      jobId: c.jobId,
      dataMode: "synthetic_demo",
      beforeScene: before.scene,
      afterScene: after.scene,
      renderParameters: { width: 128, height: 128, bandCombination: "true_color" },
      provenance: {
        dataMode: "synthetic_demo",
        provider: PROVIDER,
        collection: COLLECTION,
        attribution: ATTRIBUTION,
        license: LICENSE,
        mosaicking: null,
        sourceItemIds: [before.scene.itemId, after.scene.itemId],
        renderedAt: done && job ? jobView(job).finishedAt : null,
      },
      artifacts: done ? [artifact("before", c.beforeIndex), artifact("after", c.afterIndex)] : [],
      reviews: history.slice(0, 20).map(stripSeq),
      reviewCount: history.length,
      createdAt: c.createdAt,
    };
  };

  const stripSeq = ({ seq: _seq, ...review }: ReviewRecord): Review => review;

  const respond = async (build: () => Response | Promise<Response>) => {
    if (options.delayMs) await delay(options.delayMs);
    return build();
  };

  async function readJson(request: Request): Promise<{ ok: true; value: unknown } | { ok: false }> {
    const text = await request.text();
    try {
      const value: unknown = JSON.parse(text);
      requests.push({
        method: request.method,
        path: new URL(request.url).pathname,
        idempotencyKey: request.headers.get("idempotency-key"),
        body: value,
      });
      return { ok: true, value };
    } catch {
      requests.push({
        method: request.method,
        path: new URL(request.url).pathname,
        idempotencyKey: request.headers.get("idempotency-key"),
        body: text,
      });
      return { ok: false };
    }
  }

  function track(request: Request) {
    const url = new URL(request.url);
    requests.push({
      method: request.method,
      path: url.pathname + url.search,
      idempotencyKey: request.headers.get("idempotency-key"),
      body: null,
    });
  }

  const malformedBody = () =>
    problemResponse(400, "validation_failed", {
      detail: "The request body is not a valid JSON object.",
    });

  const unknownProperties = (body: Record<string, unknown>, allowed: string[]) => {
    const extra = Object.keys(body).find((key) => !allowed.includes(key));
    return extra === undefined ? null : invalid(`/${extra}`, "Unknown property.");
  };

  // ---------------------------------------------------------------- handlers
  const handlers: HttpHandler[] = [
    http.get("*/api/health/live", () => HttpResponse.json({ status: "ok" })),
    http.get("*/api/health/ready", () => HttpResponse.json({ status: "ready", database: "ok" })),

    http.get("*/api/sites", ({ request }) =>
      respond(() => {
        track(request);
        const url = new URL(request.url);
        const limit = parseLimit(url.searchParams.get("limit"), 100, 25);
        if (limit === null) return invalid("limit", "limit must be an integer from 1 to 100.");
        const cursor = url.searchParams.get("cursor");
        const ordered = [...state.sites].sort((a, b) =>
          a.createdAt === b.createdAt
            ? b.id.localeCompare(a.id)
            : b.createdAt.localeCompare(a.createdAt),
        );
        let offset = 0;
        if (cursor !== null) {
          const decoded = decodeCursor(cursor);
          if (!isRecord(decoded) || decoded.k !== "sites" || typeof decoded.o !== "number") {
            return invalid("cursor", "cursor is not valid for this list.");
          }
          offset = decoded.o;
        }
        const items = ordered.slice(offset, offset + limit).map(siteView);
        const next =
          offset + limit < ordered.length ? encodeCursor({ k: "sites", o: offset + limit }) : null;
        return HttpResponse.json({ items, nextCursor: next });
      }),
    ),

    http.post("*/api/sites", async ({ request }) => {
      const parsed = await readJson(request);
      return respond(() => {
        if (!parsed.ok || !isRecord(parsed.value)) return malformedBody();
        const body = parsed.value;
        const extra = unknownProperties(body, ["name", "description", "geometry"]);
        if (extra) return extra;
        const errors: { pointer: string; message: string }[] = [];
        if (typeof body.name !== "string" || body.name.length < 1 || body.name.length > 120) {
          errors.push({
            pointer: "/name",
            message: "name must be a string of 1 to 120 characters.",
          });
        }
        if (
          body.description !== undefined &&
          body.description !== null &&
          (typeof body.description !== "string" || body.description.length > 1000)
        ) {
          errors.push({
            pointer: "/description",
            message: "description must be a string of at most 1000 characters.",
          });
        }
        const geometryIssues = validateGeometry(body.geometry);
        errors.push(...geometryIssues);
        if (geometryIssues.length === 0) {
          const polygons = multiPolygonCoordinates(body.geometry as Geometry);
          if (polygons.some((polygon) => polygon.some((ring) => ringSelfIntersects(ring)))) {
            errors.push({
              pointer: "/geometry",
              message: "geometry is not valid: a ring crosses itself.",
            });
          } else {
            const area = approxAreaSquareMeters(polygons);
            if (area < 1 || area > 10_000_000_000) {
              errors.push({
                pointer: "/geometry",
                message: "area must be between 1 square metre and 10,000 square kilometres.",
              });
            }
          }
        }
        if (errors.length > 0)
          return problemResponse(400, "validation_failed", { errors: errors.slice(0, 50) });

        state.tick += 1;
        const site: SiteRecord = {
          id: mkId(0x7b1f0c52, 0x1000 + state.sites.length),
          name: body.name as string,
          description: (body.description as string | null | undefined) ?? null,
          geometry: {
            type: "MultiPolygon",
            coordinates: multiPolygonCoordinates(
              body.geometry as Geometry,
            ) as unknown as MultiPolygon["coordinates"],
          },
          areaSquareMeters: approxAreaSquareMeters(
            multiPolygonCoordinates(body.geometry as Geometry),
          ),
          createdAt: now(),
        };
        state.sites.push(site);
        return HttpResponse.json(siteView(site), {
          status: 201,
          headers: { Location: `/sites/${site.id}` },
        });
      });
    }),

    http.get("*/api/sites/:siteId", ({ request, params }) =>
      respond(() => {
        track(request);
        const id = String(params.siteId);
        if (!UUID.test(id)) return invalid("siteId", "siteId must be a UUID.");
        const site = state.sites.find((s) => s.id === id.toLowerCase());
        if (!site) return notFound("The site");
        const recent = [...state.comparisons.values()]
          .filter((c) => c.siteId === site.id)
          .sort((a, b) => b.createdAt.localeCompare(a.createdAt) || b.id.localeCompare(a.id))
          .slice(0, 10)
          .map(summaryOf);
        const detail: SiteDetail = { ...siteView(site), recentComparisons: recent };
        return HttpResponse.json(detail);
      }),
    ),

    http.post("*/api/sites/:siteId/scene-searches", async ({ request, params }) => {
      const parsed = await readJson(request);
      return respond(() => {
        const id = String(params.siteId);
        if (!UUID.test(id)) return invalid("siteId", "siteId must be a UUID.");
        const site = state.sites.find((s) => s.id === id.toLowerCase());
        if (!site) return notFound("The site");
        if (!parsed.ok || !isRecord(parsed.value)) return malformedBody();
        const body = parsed.value;
        const extra = unknownProperties(body, [
          "startTime",
          "endTime",
          "maxCloudCover",
          "limit",
          "cursor",
        ]);
        if (extra) return extra;

        const errors: { pointer: string; message: string }[] = [];
        const instant = (key: "startTime" | "endTime") => {
          const value = body[key];
          if (
            typeof value !== "string" ||
            !RFC3339.test(value) ||
            Number.isNaN(Date.parse(value))
          ) {
            errors.push({
              pointer: `/${key}`,
              message: `${key} must be an RFC 3339 date-time with a time zone.`,
            });
            return null;
          }
          return Date.parse(value);
        };
        const start = instant("startTime");
        const end = instant("endTime");
        if (start !== null && end !== null) {
          if (end <= start)
            errors.push({ pointer: "/endTime", message: "endTime must be after startTime." });
          else if ((end - start) / 86_400_000 > 366) {
            errors.push({
              pointer: "/endTime",
              message: "The interval may span at most 366 days.",
            });
          }
        }
        const maxCloud = body.maxCloudCover;
        if (
          maxCloud !== undefined &&
          (typeof maxCloud !== "number" || maxCloud < 0 || maxCloud > 100)
        ) {
          errors.push({
            pointer: "/maxCloudCover",
            message: "maxCloudCover must be a number from 0 to 100.",
          });
        }
        const limit = body.limit === undefined ? 20 : body.limit;
        if (typeof limit !== "number" || !Number.isInteger(limit) || limit < 1 || limit > 50) {
          errors.push({ pointer: "/limit", message: "limit must be an integer from 1 to 50." });
        }
        if (
          body.cursor !== undefined &&
          (typeof body.cursor !== "string" || body.cursor.length < 1)
        ) {
          errors.push({ pointer: "/cursor", message: "cursor must be a non-empty string." });
        }
        if (errors.length > 0 || start === null || end === null || typeof limit !== "number") {
          return problemResponse(400, "validation_failed", { errors });
        }

        const outcome = outcomeOf(site.name);
        if (outcome === "access-denied") {
          return problemResponse(502, "upstream_denied", {
            detail: "The imagery provider denied access to this search.",
          });
        }
        if (outcome === "rate-limited") {
          return problemResponse(429, "upstream_rate_limited", {
            detail: "The imagery provider is rate limiting searches.",
            retryAfterSeconds: 2,
          });
        }
        if (outcome === "timeout") {
          return problemResponse(504, "upstream_timeout", {
            detail: "The imagery provider did not answer the search in time.",
          });
        }

        const queryHash = JSON.stringify([
          site.id,
          body.startTime,
          body.endTime,
          maxCloud ?? null,
          limit,
        ]);
        let offset = 0;
        if (typeof body.cursor === "string") {
          const decoded = decodeCursor(body.cursor);
          if (!isRecord(decoded) || decoded.q !== queryHash || typeof decoded.o !== "number") {
            return invalid("cursor", "cursor does not belong to this search.");
          }
          offset = decoded.o;
        }

        const sitePolygons = multiPolygonCoordinates(site.geometry);
        const matches: Scene[] =
          outcome === "empty-results"
            ? []
            : fixtureScenes
                .map((f) => f.scene)
                .filter((scene) => {
                  const when = Date.parse(scene.acquiredAt);
                  return (
                    when >= start &&
                    when <= end &&
                    // Unknown cloud cover is kept, never treated as 0.
                    (typeof maxCloud !== "number" ||
                      scene.cloudCoverPercent === null ||
                      scene.cloudCoverPercent <= maxCloud) &&
                    bboxesIntersect(sitePolygons, multiPolygonCoordinates(scene.footprint))
                  );
                })
                .sort(
                  (a, b) => a.acquiredAt.localeCompare(b.acquiredAt) || a.id.localeCompare(b.id),
                );

        const items = matches.slice(offset, offset + limit);
        items.forEach((scene) => state.knownScenes.add(scene.id));
        const nextCursor =
          offset + limit < matches.length
            ? encodeCursor({ q: queryHash, o: offset + limit })
            : null;
        return HttpResponse.json({
          dataMode: "synthetic_demo",
          searchedAt: SEARCHED_AT,
          items,
          nextCursor,
        });
      });
    }),

    http.post("*/api/comparisons", async ({ request }) => {
      const parsed = await readJson(request);
      return respond(() => {
        const keys = request.headers.get("idempotency-key");
        if (keys === null || !IDEMPOTENCY_KEY.test(keys)) {
          return invalid(
            "Idempotency-Key",
            "Idempotency-Key must be 8 to 128 characters of A-Z a-z 0-9 . _ ~ -.",
          );
        }
        if (!parsed.ok || !isRecord(parsed.value)) return malformedBody();
        const body = parsed.value;
        const extra = unknownProperties(body, ["siteId", "beforeSceneId", "afterSceneId"]);
        if (extra) return extra;
        const errors: { pointer: string; message: string }[] = [];
        for (const field of ["siteId", "beforeSceneId", "afterSceneId"]) {
          if (typeof body[field] !== "string" || !UUID.test(body[field])) {
            errors.push({ pointer: `/${field}`, message: `${field} must be a UUID.` });
          }
        }
        if (errors.length > 0) return problemResponse(400, "validation_failed", { errors });

        const siteId = (body.siteId as string).toLowerCase();
        const beforeId = (body.beforeSceneId as string).toLowerCase();
        const afterId = (body.afterSceneId as string).toLowerCase();
        const site = state.sites.find((s) => s.id === siteId);
        if (!site) return notFound("The site");
        const beforeIndex = fixtureScenes.findIndex(
          (f) => f.scene.id === beforeId && state.knownScenes.has(beforeId),
        );
        const afterIndex = fixtureScenes.findIndex(
          (f) => f.scene.id === afterId && state.knownScenes.has(afterId),
        );
        if (beforeIndex < 0) return notFound("The before scene");
        if (afterIndex < 0) return notFound("The after scene");

        const before = fixtureScenes[beforeIndex].scene;
        const after = fixtureScenes[afterIndex].scene;
        if (beforeId === afterId)
          return invalid("/afterSceneId", "The two scenes must be different.");
        if (Date.parse(before.acquiredAt) >= Date.parse(after.acquiredAt)) {
          return invalid(
            "/afterSceneId",
            "beforeSceneId must be acquired strictly earlier than afterSceneId.",
          );
        }
        const sitePolygons = multiPolygonCoordinates(site.geometry);
        if (!bboxesIntersect(sitePolygons, multiPolygonCoordinates(before.footprint))) {
          return invalid("/beforeSceneId", "The scene footprint does not intersect the site.");
        }
        if (!bboxesIntersect(sitePolygons, multiPolygonCoordinates(after.footprint))) {
          return invalid("/afterSceneId", "The scene footprint does not intersect the site.");
        }

        const hash = JSON.stringify({ siteId, beforeSceneId: beforeId, afterSceneId: afterId });
        const existing = state.keys.get(keys);
        let comparison: ComparisonRecord;
        if (existing) {
          if (existing.hash !== hash) {
            return problemResponse(409, "idempotency_conflict", {
              detail: "This Idempotency-Key was already used with a different request.",
            });
          }
          comparison = state.comparisons.get(existing.comparisonId)!;
        } else {
          state.comparisonCount += 1;
          const n = state.comparisonCount;
          comparison = {
            id: mkId(0x9c8f7e6d, n),
            number: n,
            siteId,
            jobId: mkId(0x5d0d2d9e, n),
            beforeIndex,
            afterIndex,
            outcome: outcomeOf(site.name),
            createdAt: now(),
            artifactIds: { before: mkId(0x3f2a1b0c, n * 2), after: mkId(0x4a3b2c1d, n * 2 + 1) },
          };
          state.comparisons.set(comparison.id, comparison);
          state.jobs.set(comparison.jobId, {
            id: comparison.jobId,
            comparisonId: comparison.id,
            createdAt: comparison.createdAt,
            outcome: comparison.outcome,
            polls: 0,
          });
          state.keys.set(keys, { hash, comparisonId: comparison.id });
        }
        const job = state.jobs.get(comparison.jobId)!;
        return HttpResponse.json(
          {
            jobId: job.id,
            comparisonId: comparison.id,
            state: jobView(job).state,
            jobUrl: `/jobs/${job.id}`,
          },
          { status: 202, headers: { Location: `/jobs/${job.id}` } },
        );
      });
    }),

    http.get("*/api/jobs/:jobId", ({ request, params }) =>
      respond(() => {
        track(request);
        const id = String(params.jobId);
        if (!UUID.test(id)) return invalid("jobId", "jobId must be a UUID.");
        const job = state.jobs.get(id.toLowerCase());
        if (!job) return notFound("The job");
        job.polls += 1;
        return HttpResponse.json(jobView(job));
      }),
    ),

    http.get("*/api/comparisons/:comparisonId", ({ request, params }) =>
      respond(() => {
        track(request);
        const id = String(params.comparisonId);
        if (!UUID.test(id)) return invalid("comparisonId", "comparisonId must be a UUID.");
        const comparison = state.comparisons.get(id.toLowerCase());
        if (!comparison) return notFound("The comparison");
        return HttpResponse.json(comparisonView(comparison));
      }),
    ),

    http.get("*/api/comparisons/:comparisonId/reviews", ({ request, params }) =>
      respond(() => {
        track(request);
        const id = String(params.comparisonId);
        if (!UUID.test(id)) return invalid("comparisonId", "comparisonId must be a UUID.");
        const comparison = state.comparisons.get(id.toLowerCase());
        if (!comparison) return notFound("The comparison");
        const url = new URL(request.url);
        const limit = parseLimit(url.searchParams.get("limit"), 100, 25);
        if (limit === null) return invalid("limit", "limit must be an integer from 1 to 100.");
        const cursor = url.searchParams.get("cursor");
        let before = Number.POSITIVE_INFINITY;
        if (cursor !== null) {
          const decoded = decodeCursor(cursor);
          if (!isRecord(decoded) || decoded.k !== "reviews" || typeof decoded.before !== "number") {
            return invalid("cursor", "cursor is not valid for this list.");
          }
          before = decoded.before;
        }
        const newestFirst = [...(state.reviews.get(comparison.id) ?? [])]
          .reverse()
          .filter((r) => r.seq < before);
        const page = newestFirst.slice(0, limit);
        const hasMore = newestFirst.length > page.length;
        return HttpResponse.json({
          items: page.map(stripSeq),
          nextCursor: hasMore
            ? encodeCursor({ k: "reviews", before: page[page.length - 1].seq })
            : null,
        });
      }),
    ),

    http.post("*/api/comparisons/:comparisonId/reviews", async ({ request, params }) => {
      const parsed = await readJson(request);
      return respond(() => {
        const id = String(params.comparisonId);
        if (!UUID.test(id)) return invalid("comparisonId", "comparisonId must be a UUID.");
        const comparison = state.comparisons.get(id.toLowerCase());
        if (!comparison) return notFound("The comparison");
        if (!parsed.ok || !isRecord(parsed.value)) return malformedBody();
        const body = parsed.value;
        const extra = unknownProperties(body, ["decision", "note"]);
        if (extra) return extra;
        const errors: { pointer: string; message: string }[] = [];
        if (
          body.decision !== "change_observed" &&
          body.decision !== "no_change" &&
          body.decision !== "uncertain"
        ) {
          errors.push({
            pointer: "/decision",
            message: "decision must be change_observed, no_change or uncertain.",
          });
        }
        if (
          body.note !== undefined &&
          body.note !== null &&
          (typeof body.note !== "string" || body.note.length > 2000)
        ) {
          errors.push({
            pointer: "/note",
            message: "note must be a string of at most 2000 characters.",
          });
        }
        if (errors.length > 0) return problemResponse(400, "validation_failed", { errors });

        state.reviewCount += 1;
        const list = state.reviews.get(comparison.id) ?? [];
        const seq = (list[list.length - 1]?.seq ?? 0) + 1;
        const review: ReviewRecord = {
          seq,
          id: mkId(0x1a2b3c4d, state.reviewCount * 1000 + seq),
          comparisonId: comparison.id,
          decision: body.decision as ReviewDecision,
          note: (body.note as string | null | undefined) ?? null,
          actorLabel: "local-demo-user",
          createdAt: now(),
        };
        state.reviews.set(comparison.id, [...list, review]);
        return HttpResponse.json(stripSeq(review), { status: 201 });
      });
    }),

    http.get("*/api/artifacts/:artifactId", ({ request, params }) =>
      respond(() => {
        track(request);
        const id = String(params.artifactId);
        if (!UUID.test(id)) return invalid("artifactId", "artifactId must be a UUID.");
        for (const c of state.comparisons.values()) {
          const role =
            c.artifactIds.before === id.toLowerCase()
              ? "before"
              : c.artifactIds.after === id.toLowerCase()
                ? "after"
                : null;
          // Artifacts are invisible until the job has succeeded.
          if (role && jobSucceeded(c) && c.outcome !== "missing-artifacts") {
            const png = fixtureScenes[role === "before" ? c.beforeIndex : c.afterIndex].png;
            return new HttpResponse(png as BodyInit, {
              headers: {
                "Content-Type": "image/png",
                "Cache-Control": "public, max-age=31536000, immutable",
              },
            });
          }
        }
        return notFound("The artifact");
      }),
    ),
  ];

  return {
    handlers,
    requests,
    reset: () => {
      state = initialState();
      requests.length = 0;
    },
  };
}

export type MockBackend = ReturnType<typeof createMockBackend>;
