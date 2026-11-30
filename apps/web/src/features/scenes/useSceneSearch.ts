import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useSearchParams } from "react-router";
import type { Scene } from "../../generated/api";
import { sceneSearchOptions } from "../../lib/api/queries";
import {
  defaultFilters,
  filtersFromParams,
  paramsFromFilters,
  requestFromFilters,
  type SearchFilters,
} from "./searchParams";

const PLACEHOLDER = requestFromFilters(defaultFilters);

/** URL-driven scene search: filters in the query string, results in TanStack Query. */
export function useSceneSearch(siteId: string) {
  const [params, setParams] = useSearchParams();
  const queryClient = useQueryClient();
  const filters = filtersFromParams(params);
  const parsed = filters ? requestFromFilters(filters) : null;
  const request = parsed?.ok ? parsed.request : null;
  const [cancelledKey, setCancelledKey] = useState<string | null>(null);

  const options = sceneSearchOptions(
    siteId,
    request ?? (PLACEHOLDER.ok ? PLACEHOLDER.request : { startTime: "", endTime: "" }),
  );
  const query = useInfiniteQuery({ ...options, enabled: request !== null });
  const keyText = JSON.stringify(options.queryKey);

  const scenes: Scene[] = query.data?.pages.flatMap((page) => page.items) ?? [];
  const firstPage = query.data?.pages[0];

  return {
    filters,
    filterErrors: parsed && !parsed.ok ? parsed.errors : {},
    active: request !== null,
    query,
    scenes,
    searchedAt: firstPage?.searchedAt ?? null,
    dataMode: firstPage?.dataMode ?? null,
    cancelled: cancelledKey === keyText && query.fetchStatus === "idle" && !query.data,
    submit: (next: SearchFilters) => {
      setCancelledKey(null);
      const nextParams = paramsFromFilters(next);
      if (nextParams.toString() === params.toString()) void query.refetch();
      else setParams(nextParams);
    },
    cancel: () => {
      setCancelledKey(keyText);
      void queryClient.cancelQueries({ queryKey: options.queryKey });
    },
  };
}

export type SceneSearchState = ReturnType<typeof useSceneSearch>;
