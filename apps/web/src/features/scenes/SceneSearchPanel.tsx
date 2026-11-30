import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import CircularProgress from "@mui/material/CircularProgress";
import Stack from "@mui/material/Stack";
import TextField from "@mui/material/TextField";
import Typography from "@mui/material/Typography";
import { useState, type FormEvent } from "react";
import { DataModeBadge } from "../../components/DataModeBadge";
import { ErrorState } from "../../components/ErrorState";
import type { SiteDetail } from "../../generated/api";
import { formatUtc } from "../../lib/format";
import { sceneSelected } from "../../state/comparisonUiSlice";
import { useAppDispatch, useAppSelector } from "../../state/store";
import { SceneTable } from "./SceneTable";
import {
  defaultFilters,
  requestFromFilters,
  type FilterErrors,
  type SearchFilters,
} from "./searchParams";
import type { SceneSearchState } from "./useSceneSearch";

export function SceneSearchPanel({ site, search }: { site: SiteDetail; search: SceneSearchState }) {
  const { query } = search;
  const dispatch = useAppDispatch();
  const { beforeSceneId, afterSceneId } = useAppSelector((state) => state.comparisonUi);

  // The form draft is local; the URL changes only on submit. It restarts when the URL changes.
  const initial = search.filters ?? defaultFilters;
  const [draft, setDraft] = useState<SearchFilters>(initial);
  const [draftErrors, setDraftErrors] = useState<FilterErrors>({});
  const errors = { ...search.filterErrors, ...draftErrors };

  const submit = (event: FormEvent) => {
    event.preventDefault();
    const result = requestFromFilters(draft);
    setDraftErrors(result.ok ? {} : result.errors);
    if (result.ok) search.submit(draft);
  };
  const field = (name: keyof SearchFilters) => ({
    value: draft[name],
    onChange: (e: { target: { value: string } }) => setDraft({ ...draft, [name]: e.target.value }),
    error: errors[name] !== undefined,
    helperText: errors[name],
  });

  const isLoading = query.isFetching && !query.isFetchingNextPage;
  const stale = query.isError && query.data !== undefined;

  return (
    <Stack spacing={2} component="section" aria-labelledby="scene-search-heading">
      <Typography variant="h5" component="h2" id="scene-search-heading">
        Find scenes
      </Typography>
      <Box component="form" onSubmit={submit} noValidate aria-label="Scene search filters">
        <Stack
          direction="row"
          spacing={2}
          useFlexGap
          sx={{ flexWrap: "wrap", alignItems: "flex-start" }}
        >
          <TextField
            label="Start date"
            type="date"
            size="small"
            slotProps={{ inputLabel: { shrink: true } }}
            {...field("start")}
          />
          <TextField
            label="End date"
            type="date"
            size="small"
            slotProps={{ inputLabel: { shrink: true } }}
            {...field("end")}
          />
          <TextField
            label="Max scene cloud cover (%)"
            size="small"
            slotProps={{ htmlInput: { inputMode: "decimal" } }}
            {...field("maxCloud")}
          />
          <TextField
            label="Results per page"
            size="small"
            slotProps={{ htmlInput: { inputMode: "numeric" } }}
            {...field("limit")}
          />
          <Button type="submit" variant="contained">
            Search scenes
          </Button>
          {isLoading && (
            <Button type="button" onClick={search.cancel}>
              Cancel search
            </Button>
          )}
        </Stack>
      </Box>
      <Typography variant="caption">
        Scenes with unknown cloud cover are still listed when a cloud filter is set.
      </Typography>

      <div aria-live="polite" aria-busy={isLoading}>
        {!search.active && !isLoading && (
          <Typography data-testid="search-idle">Choose dates and search to see scenes.</Typography>
        )}
        {isLoading && !query.data && (
          <Box role="status" sx={{ display: "flex", gap: 2 }}>
            <CircularProgress size={24} aria-hidden="true" />
            <Typography>Searching for scenes…</Typography>
          </Box>
        )}
        {search.cancelled && (
          <Alert severity="info" data-testid="search-cancelled">
            Search cancelled. No results were loaded.
          </Alert>
        )}
      </div>

      {query.isError && (
        <>
          {stale && (
            <Alert severity="warning" data-testid="stale-results">
              Refreshing failed. The scenes below are from an earlier search and may be out of date.
            </Alert>
          )}
          <ErrorState
            error={query.error}
            subject="Scene search"
            onRetry={() => void query.refetch()}
          />
        </>
      )}

      {query.data && query.data.pages[0].items.length === 0 && !query.isError && (
        <Alert severity="info" data-testid="search-empty">
          No scenes match this site and interval. Widen the dates or raise the cloud limit.
        </Alert>
      )}

      {search.scenes.length > 0 && (
        <Stack spacing={1}>
          <Stack
            direction="row"
            spacing={1}
            sx={{ alignItems: "center", flexWrap: "wrap" }}
            useFlexGap
          >
            {search.dataMode && <DataModeBadge mode={search.dataMode} />}
            {search.searchedAt && (
              <Typography variant="body2" data-testid="searched-at">
                Search ran at {formatUtc(search.searchedAt)}. This is not when the scenes were
                acquired.
              </Typography>
            )}
            {query.isFetching && !isLoading && (
              <Typography variant="caption" role="status">
                Updating…
              </Typography>
            )}
          </Stack>
          <Alert severity="info" icon={false} data-testid="cloud-note">
            Scene cloud cover is one figure for the whole scene. It is not the share of this site
            that is clear. Footprint coverage only says how much of the site the scene covers
            geometrically.
          </Alert>
          <SceneTable
            site={site}
            scenes={search.scenes}
            beforeSceneId={beforeSceneId}
            afterSceneId={afterSceneId}
            onSelect={(role, sceneId) => dispatch(sceneSelected({ role, sceneId }))}
          />
          <Typography variant="body2" data-testid="scene-count">
            {search.scenes.length} scene{search.scenes.length === 1 ? "" : "s"} loaded.
          </Typography>
          {query.hasNextPage && (
            <Button
              onClick={() => void query.fetchNextPage()}
              disabled={query.isFetchingNextPage}
              sx={{ alignSelf: "flex-start" }}
            >
              {query.isFetchingNextPage ? "Loading…" : "Load more scenes"}
            </Button>
          )}
        </Stack>
      )}
    </Stack>
  );
}
