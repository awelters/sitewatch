// @vitest-environment node
//
// The fixture backend is a hand-written stand-in for the real API, so it must itself obey the
// contract. These tests call it through the generated client and check every success body
// against the generated Zod schemas, plus the fake-mode triggers from contracts/README.md.
import { createHash } from "node:crypto";
import { describe, expect, it } from "vite-plus/test";
import {
  createComparison,
  getArtifact,
  getComparison,
  getJob,
  listComparisonReviews,
  listSites,
  searchSiteScenes,
  createComparisonReview,
  createSite,
  type Comparison,
} from "../generated/api";
import {
  CreateComparisonReviewResponse,
  CreateSiteResponse,
  GetComparisonResponse,
  GetJobResponse,
  ListComparisonReviewsResponse,
  ListSitesResponse,
  SearchSiteScenesResponse,
} from "../generated/zod";
import { ApiError } from "../lib/api/fetcher";
import { parseResponse } from "../lib/api/validate";
import { createComparisonFor, jobStates } from "../test-utils/api";
import { useMockBackend } from "../test-utils/mockServer";
import { fixtureScenes } from "./fixtures";
import { sha256Hex } from "./sha256";

const SITE_A = "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10";
const SEED_COMPARISON = "9c8f7e6d-5b4a-4c3d-8e2f-1a0b9c8d7e6f";
const WIDE = { startTime: "2022-05-01T00:00:00Z", endTime: "2022-10-31T23:59:59Z" };

async function failure(promise: Promise<unknown>): Promise<ApiError> {
  try {
    await promise;
  } catch (error) {
    if (error instanceof ApiError) return error;
    throw error;
  }
  throw new Error("expected the request to fail");
}

describe("fixture backend follows the contract", () => {
  useMockBackend();

  it("computes the same SHA-256 as node:crypto for every fixture image", () => {
    for (const { png } of fixtureScenes) {
      expect(sha256Hex(png)).toBe(createHash("sha256").update(png).digest("hex"));
    }
  });

  it("returns schema-valid, oldest-first scene searches with null cloud preserved", async () => {
    const res = await searchSiteScenes(SITE_A, { ...WIDE, maxCloudCover: 40 });
    const body = parseResponse(SearchSiteScenesResponse, res);
    expect(body.items.map((s) => s.itemId)).toEqual([
      "synthetic-scene-0001",
      "synthetic-scene-0002",
      "synthetic-scene-0004",
      "synthetic-scene-0005",
    ]);
    expect(body.items[1].cloudCoverPercent).toBeNull();
    expect(body.nextCursor).toBeNull();
  });

  it("pages with an opaque cursor bound to the query", async () => {
    const first = parseResponse(
      SearchSiteScenesResponse,
      await searchSiteScenes(SITE_A, { ...WIDE, limit: 4 }),
    );
    expect(first.items).toHaveLength(4);
    expect(first.nextCursor).not.toBeNull();
    const second = parseResponse(
      SearchSiteScenesResponse,
      await searchSiteScenes(SITE_A, { ...WIDE, limit: 4, cursor: first.nextCursor! }),
    );
    expect(second.items.map((s) => s.itemId)).toEqual([
      "synthetic-scene-0005",
      "synthetic-scene-0006",
    ]);
    const mismatch = await failure(
      searchSiteScenes(SITE_A, { ...WIDE, limit: 3, cursor: first.nextCursor! }),
    );
    expect(mismatch.problem?.errors?.[0].pointer).toBe("cursor");
  });

  it("rejects bad search input with pointers", async () => {
    const error = await failure(
      searchSiteScenes(SITE_A, { startTime: "2022-05-01", endTime: "2022-06-01T00:00:00Z" }),
    );
    expect(error.status).toBe(400);
    expect(error.problem?.errors?.[0].pointer).toBe("/startTime");
  });

  it("answers each fake-outcome site name with its documented search failure", async () => {
    const sites = parseResponse(ListSitesResponse, await listSites({ limit: 100 }));
    const idOf = (name: string) => sites.items.find((s) => s.name === name)!.id;

    const denied = await failure(searchSiteScenes(idOf("fake-outcome:access-denied"), WIDE));
    expect([denied.status, denied.code]).toEqual([502, "upstream_denied"]);

    const limited = await failure(searchSiteScenes(idOf("fake-outcome:rate-limited"), WIDE));
    expect([limited.status, limited.code, limited.retryAfterSeconds]).toEqual([
      429,
      "upstream_rate_limited",
      2,
    ]);

    const timeout = await failure(searchSiteScenes(idOf("fake-outcome:timeout"), WIDE));
    expect([timeout.status, timeout.code]).toEqual([504, "upstream_timeout"]);

    const empty = parseResponse(
      SearchSiteScenesResponse,
      await searchSiteScenes(idOf("fake-outcome:empty-results"), WIDE),
    );
    expect(empty.items).toEqual([]);
  });

  it("creates sites with server-side rules the client does not check", async () => {
    const bowtie = await failure(
      createSite({
        name: "Bowtie",
        geometry: {
          type: "Polygon",
          coordinates: [
            [
              [-93.3, 44.9],
              [-93.29, 44.91],
              [-93.29, 44.9],
              [-93.3, 44.91],
              [-93.3, 44.9],
            ],
          ],
        },
      }),
    );
    expect(bowtie.problem?.errors?.[0].pointer).toBe("/geometry");

    const created = parseResponse(
      CreateSiteResponse,
      await createSite({
        name: "New site",
        geometry: {
          type: "Polygon",
          coordinates: [
            [
              [-93.3, 44.9],
              [-93.29, 44.9],
              [-93.29, 44.91],
              [-93.3, 44.91],
              [-93.3, 44.9],
            ],
          ],
        },
      }),
    );
    expect(created.description).toBeNull();
    expect(created.geometry.type).toBe("MultiPolygon");
  });

  it("replays an idempotent comparison and rejects a different body with 409", async () => {
    const first = await createComparisonFor("Synthetic Site A", "idem-key-0001");
    const replay = await createComparison(
      {
        siteId: first.site.id,
        beforeSceneId: first.scenes[1].id,
        afterSceneId: first.scenes[4].id,
      },
      { headers: { "Idempotency-Key": "idem-key-0001" } },
    );
    expect((replay.data as { jobId: string }).jobId).toBe(first.accepted.jobId);
    const conflict = await failure(
      createComparison(
        {
          siteId: first.site.id,
          beforeSceneId: first.scenes[0].id,
          afterSceneId: first.scenes[4].id,
        },
        { headers: { "Idempotency-Key": "idem-key-0001" } },
      ),
    );
    expect([conflict.status, conflict.code]).toEqual([409, "idempotency_conflict"]);
    const missing = await failure(
      createComparison({
        siteId: first.site.id,
        beforeSceneId: first.scenes[0].id,
        afterSceneId: first.scenes[1].id,
      }),
    );
    expect(missing.problem?.errors?.[0].pointer).toBe("Idempotency-Key");
  });

  it("validates scene order and unknown scenes before accepting a comparison", async () => {
    const { site, scenes } = await createComparisonFor("Synthetic Site A", "idem-key-0002");
    const reversed = await failure(
      createComparison(
        { siteId: site.id, beforeSceneId: scenes[4].id, afterSceneId: scenes[1].id },
        { headers: { "Idempotency-Key": "idem-key-0003" } },
      ),
    );
    expect(reversed.problem?.errors?.[0].pointer).toBe("/afterSceneId");
    const unknown = await failure(
      createComparison(
        {
          siteId: site.id,
          beforeSceneId: "0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1fff",
          afterSceneId: scenes[1].id,
        },
        { headers: { "Idempotency-Key": "idem-key-0004" } },
      ),
    );
    expect(unknown.status).toBe(404);
  });

  it("progresses a job queued -> running -> succeeded by poll count, then serves artifacts", async () => {
    const { accepted } = await createComparisonFor("Synthetic Site A", "idem-key-0005");
    expect(accepted.state).toBe("queued");
    const views = await jobStates(accepted.jobId, 4);
    expect(views.map((v) => v.state)).toEqual(["queued", "running", "succeeded", "succeeded"]);
    views.forEach((v) => parseResponse(GetJobResponse, { data: v }));
    expect(views[2].comparisonUrl).toBe(`/comparisons/${accepted.comparisonId}`);

    const comparison = parseResponse(
      GetComparisonResponse,
      await getComparison(accepted.comparisonId),
    );
    expect(comparison.artifacts.map((a) => a.role)).toEqual(["before", "after"]);
    expect(comparison.provenance.renderedAt).not.toBeNull();
    const image = await getArtifact(comparison.artifacts[0].id);
    expect((image.data as Blob).type).toBe("image/png");
  });

  it("keeps artifacts invisible until the job succeeded", async () => {
    const { accepted } = await createComparisonFor("Synthetic Site A", "idem-key-0006");
    const early = (await getComparison(accepted.comparisonId)).data as Comparison;
    expect(early.artifacts).toEqual([]);
    expect(early.provenance.renderedAt).toBeNull();
  });

  it.each([
    [
      "fake-outcome:processing-failed",
      ["queued", "running", "failed"],
      "processing_failed",
      false,
      1,
    ],
    ["fake-outcome:render-denied", ["queued", "running", "failed"], "upstream_denied", false, 1],
    [
      "fake-outcome:render-timeout",
      ["queued", "running", "queued", "running", "queued", "running", "failed"],
      "upstream_timeout",
      true,
      3,
    ],
    [
      "fake-outcome:render-rate-limited",
      ["queued", "running", "queued", "running", "queued", "running", "failed"],
      "upstream_rate_limited",
      true,
      3,
    ],
  ])("fails %s deterministically", async (siteName, states, code, retryable, attempts) => {
    const { accepted } = await createComparisonFor(siteName, `idem-${code}-${attempts}`);
    const views = await jobStates(accepted.jobId, states.length);
    expect(views.map((v) => v.state)).toEqual(states);
    const last = views[views.length - 1];
    expect(last.failure).toMatchObject({ code, retryable });
    expect(last.attempts).toBe(attempts);
    expect((await getJob(accepted.jobId)).data).toMatchObject({ state: "failed" });
  });

  it("pages reviews newest first and appends with the demo actor label", async () => {
    const first = parseResponse(
      ListComparisonReviewsResponse,
      await listComparisonReviews(SEED_COMPARISON, { limit: 10 }),
    );
    expect(first.items).toHaveLength(10);
    expect(first.nextCursor).not.toBeNull();
    const comparison = parseResponse(GetComparisonResponse, await getComparison(SEED_COMPARISON));
    expect([comparison.reviews.length, comparison.reviewCount]).toEqual([20, 23]);

    const created = parseResponse(
      CreateComparisonReviewResponse,
      await createComparisonReview(SEED_COMPARISON, { decision: "uncertain" }),
    );
    expect(created).toMatchObject({ note: null, actorLabel: "local-demo-user" });
    const after = parseResponse(
      ListComparisonReviewsResponse,
      await listComparisonReviews(SEED_COMPARISON, { limit: 1 }),
    );
    expect(after.items[0].id).toBe(created.id);

    const bad = await failure(
      createComparisonReview(SEED_COMPARISON, { decision: "bogus" as "uncertain" }),
    );
    expect(bad.problem?.errors?.[0].pointer).toBe("/decision");
  });

  it("returns 404 problems for unknown ids and 400 for malformed ones", async () => {
    const unknown = await failure(getComparison("9c8f7e6d-5b4a-4c3d-8e2f-1a0b9c8d0000"));
    expect(unknown.status).toBe(404);
    expect(unknown.problem?.code).toBe("not_found");
    const malformed = await failure(getComparison("not-a-uuid"));
    expect(malformed.problem?.errors?.[0].pointer).toBe("comparisonId");
  });
});
