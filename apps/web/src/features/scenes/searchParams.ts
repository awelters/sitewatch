import type { SceneSearchRequest } from "../../generated/api";
import { SearchSiteScenesBody } from "../../generated/zod";
import { validateInput } from "../../lib/api/validate";

/**
 * The scene filters live in the URL (`?start=&end=&maxCloud=&limit=`) so a search can be shared
 * and survives a reload. A search is active when both dates are present.
 */
export const DEFAULT_START = "2022-05-01";
export const DEFAULT_END = "2022-10-31";
export const DEFAULT_LIMIT = 20;
export const MAX_SPAN_DAYS = 366;

export interface SearchFilters {
  start: string;
  end: string;
  maxCloud: string;
  limit: string;
}

export const defaultFilters: SearchFilters = {
  start: DEFAULT_START,
  end: DEFAULT_END,
  maxCloud: "",
  limit: String(DEFAULT_LIMIT),
};

export type FilterErrors = Partial<Record<keyof SearchFilters, string>>;

export function filtersFromParams(params: URLSearchParams): SearchFilters | null {
  const start = params.get("start");
  const end = params.get("end");
  if (start === null || end === null) return null;
  return {
    start,
    end,
    maxCloud: params.get("maxCloud") ?? "",
    limit: params.get("limit") ?? String(DEFAULT_LIMIT),
  };
}

export function paramsFromFilters(filters: SearchFilters): URLSearchParams {
  const params = new URLSearchParams({ start: filters.start, end: filters.end });
  if (filters.maxCloud.trim() !== "") params.set("maxCloud", filters.maxCloud.trim());
  if (filters.limit !== String(DEFAULT_LIMIT)) params.set("limit", filters.limit);
  return params;
}

function parseDate(text: string): number | null {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(text)) return null;
  const time = Date.parse(`${text}T00:00:00Z`);
  return Number.isNaN(time) || new Date(time).toISOString().slice(0, 10) !== text ? null : time;
}

export type RequestResult =
  | { ok: true; request: SceneSearchRequest }
  | { ok: false; errors: FilterErrors };

/** Filters to an API request. Dates are whole UTC days: 00:00:00Z of start to 23:59:59Z of end. */
export function requestFromFilters(filters: SearchFilters): RequestResult {
  const errors: FilterErrors = {};
  const start = parseDate(filters.start);
  const end = parseDate(filters.end);
  if (start === null) errors.start = "Enter a start date (YYYY-MM-DD).";
  if (end === null) errors.end = "Enter an end date (YYYY-MM-DD).";
  if (start !== null && end !== null) {
    if (end <= start) errors.end = "The end date must be after the start date.";
    else if ((end - start) / 86_400_000 > MAX_SPAN_DAYS) {
      errors.end = `The interval may span at most ${MAX_SPAN_DAYS} days.`;
    }
  }

  let maxCloudCover: number | undefined;
  if (filters.maxCloud.trim() !== "") {
    maxCloudCover = Number(filters.maxCloud);
    if (!Number.isFinite(maxCloudCover) || maxCloudCover < 0 || maxCloudCover > 100) {
      errors.maxCloud = "Enter a percentage from 0 to 100, or leave blank.";
    }
  }
  const limit = Number(filters.limit);
  if (!Number.isInteger(limit) || limit < 1 || limit > 50) {
    errors.limit = "Results per page must be a whole number from 1 to 50.";
  }
  if (Object.keys(errors).length > 0) return { ok: false, errors };

  const body: Record<string, unknown> = {
    startTime: `${filters.start}T00:00:00Z`,
    endTime: `${filters.end}T23:59:59Z`,
    limit,
  };
  if (maxCloudCover !== undefined) body.maxCloudCover = maxCloudCover;
  const result = validateInput(SearchSiteScenesBody, body);
  return result.ok
    ? { ok: true, request: result.data as SceneSearchRequest }
    : { ok: false, errors: { start: result.errors[0]?.message ?? "Invalid search." } };
}
