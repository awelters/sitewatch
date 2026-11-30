import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query";
import {
  getArtifact,
  getComparison,
  getGetArtifactQueryKey,
  getGetComparisonQueryKey,
  getGetJobQueryKey,
  getGetSiteQueryKey,
  getJob,
  getSite,
  listComparisonReviews,
  listSites,
  searchSiteScenes,
  type Comparison,
  type Job,
  type ReviewList,
  type SceneSearchRequest,
  type SceneSearchResult,
  type SiteDetail,
  type SiteList,
} from "../../generated/api";
import {
  GetComparisonResponse,
  GetJobResponse,
  GetSiteResponse,
  ListComparisonReviewsResponse,
  ListSitesResponse,
  SearchSiteScenesResponse,
} from "../../generated/zod";
import { ApiError } from "./fetcher";
import { validated } from "./validate";

declare module "@tanstack/react-query" {
  interface Register {
    defaultError: ApiError;
  }
}

/**
 * Automatic retries are for transport trouble only. Every contract error (4xx, provider denied,
 * rate limited, timeout) is shown to the user, who decides to retry; a 429 must not be hammered.
 */
export function retryPolicy(failureCount: number, error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  if (error.kind === "network") return failureCount < 2;
  if (error.kind === "http" && (error.status === 500 || error.status === 503))
    return failureCount < 1;
  return false;
}

export const SITES_PAGE_SIZE = 25;
export const REVIEWS_PAGE_SIZE = 10;

export const siteListOptions = () =>
  infiniteQueryOptions({
    queryKey: ["sites", "list"] as const,
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam, signal }) =>
      validated<SiteList>(
        ListSitesResponse,
        await listSites({ limit: SITES_PAGE_SIZE, cursor: pageParam }, { signal }),
      ),
    getNextPageParam: (last) => last.nextCursor ?? undefined,
  });

export const siteOptions = (siteId: string) =>
  queryOptions({
    queryKey: getGetSiteQueryKey(siteId),
    queryFn: async ({ signal }) =>
      validated<SiteDetail>(GetSiteResponse, await getSite(siteId, { signal })),
  });

/**
 * Scene search is a POST in the contract but a read in meaning, so it is modelled as a query: a
 * changed filter changes the key, which makes TanStack Query abort the obsolete request through
 * the AbortSignal that reaches `fetch`.
 */
export const sceneSearchOptions = (siteId: string, request: SceneSearchRequest) =>
  infiniteQueryOptions({
    queryKey: ["scene-search", siteId, request] as const,
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam, signal }) =>
      validated<SceneSearchResult>(
        SearchSiteScenesResponse,
        await searchSiteScenes(siteId, { ...request, cursor: pageParam }, { signal }),
      ),
    getNextPageParam: (last) => last.nextCursor ?? undefined,
  });

export function isTerminalJobState(state: Job["state"] | undefined): boolean {
  return state === "succeeded" || state === "failed";
}

/** Polls until the job is terminal (or the poll itself fails with a non-retryable error). */
export const jobOptions = (jobId: string, pollIntervalMs: number) =>
  queryOptions({
    queryKey: getGetJobQueryKey(jobId),
    queryFn: async ({ signal }) => validated<Job>(GetJobResponse, await getJob(jobId, { signal })),
    refetchInterval: (query) => {
      if (isTerminalJobState(query.state.data?.state)) return false;
      const error = query.state.error;
      if (error instanceof ApiError && error.status !== null && error.status < 500) return false;
      return pollIntervalMs;
    },
  });

export const comparisonOptions = (comparisonId: string) =>
  queryOptions({
    queryKey: getGetComparisonQueryKey(comparisonId),
    queryFn: async ({ signal }) =>
      validated<Comparison>(GetComparisonResponse, await getComparison(comparisonId, { signal })),
  });

export const reviewsKey = (comparisonId: string) => ["comparison-reviews", comparisonId] as const;

export const reviewListOptions = (comparisonId: string) =>
  infiniteQueryOptions({
    queryKey: reviewsKey(comparisonId),
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam, signal }) =>
      validated<ReviewList>(
        ListComparisonReviewsResponse,
        await listComparisonReviews(
          comparisonId,
          { limit: REVIEWS_PAGE_SIZE, cursor: pageParam },
          { signal },
        ),
      ),
    getNextPageParam: (last) => last.nextCursor ?? undefined,
  });

/** Artifacts are immutable, so a fetched image is never stale. */
export const artifactOptions = (artifactId: string) =>
  queryOptions({
    queryKey: getGetArtifactQueryKey(artifactId),
    staleTime: Infinity,
    queryFn: async ({ signal }) => {
      const { data } = await getArtifact(artifactId, { signal });
      if (typeof data !== "object" || data === null || !("size" in data)) {
        throw new ApiError({
          kind: "invalid_response",
          status: 200,
          problem: null,
          message: "The artifact response was not an image.",
        });
      }
      return data as Blob;
    },
  });
