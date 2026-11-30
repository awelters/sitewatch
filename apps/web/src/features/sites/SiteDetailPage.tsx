import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import CircularProgress from "@mui/material/CircularProgress";
import Link from "@mui/material/Link";
import Stack from "@mui/material/Stack";
import Typography from "@mui/material/Typography";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useMemo } from "react";
import { Link as RouterLink, useLocation, useParams } from "react-router";
import { DataModeBadge } from "../../components/DataModeBadge";
import { ErrorState } from "../../components/ErrorState";
import type { SiteDetail } from "../../generated/api";
import { siteOptions } from "../../lib/api/queries";
import { formatArea, formatDateOnly, formatUtc } from "../../lib/format";
import { multiPolygonCoordinates } from "../../lib/geo/geometry";
import { siteOpened } from "../../state/comparisonUiSlice";
import { useAppDispatch, useAppSelector } from "../../state/store";
import { StartComparison } from "../comparison/StartComparison";
import { GeoMap, type MapLayer } from "../map/GeoMap";
import { GeometryText } from "../map/GeometryText";
import { SceneSearchPanel } from "../scenes/SceneSearchPanel";
import { useSceneSearch } from "../scenes/useSceneSearch";

export function SiteDetailPage() {
  const { siteId = "" } = useParams();
  const query = useQuery(siteOptions(siteId));

  if (query.isPending) {
    return (
      <Box role="status" sx={{ display: "flex", gap: 2 }}>
        <CircularProgress size={24} aria-hidden="true" />
        <Typography>Loading site…</Typography>
      </Box>
    );
  }
  if (query.isError) {
    return (
      <ErrorState
        error={query.error}
        subject="Loading the site"
        onRetry={() => void query.refetch()}
      />
    );
  }
  return <SiteDetailView siteId={siteId} site={query.data} />;
}

function SiteDetailView({ siteId, site }: { siteId: string; site: SiteDetail }) {
  const dispatch = useAppDispatch();
  const location = useLocation();
  const search = useSceneSearch(siteId);
  const selectedBefore = useAppSelector((state) => state.comparisonUi.beforeSceneId);
  const selectedAfter = useAppSelector((state) => state.comparisonUi.afterSceneId);

  useEffect(() => {
    dispatch(siteOpened(site.id));
  }, [dispatch, site.id]);

  const layers = useMemo<MapLayer[]>(() => {
    const selected = new Set([selectedBefore, selectedAfter]);
    const groups = new Map<
      string,
      { polygons: ReturnType<typeof multiPolygonCoordinates>; ids: string[]; selected: boolean }
    >();
    for (const scene of search.scenes) {
      const polygons = multiPolygonCoordinates(scene.footprint);
      const key = JSON.stringify(polygons);
      const group = groups.get(key) ?? { polygons, ids: [], selected: false };
      group.ids.push(scene.itemId);
      group.selected ||= selected.has(scene.id);
      groups.set(key, group);
    }
    return [
      {
        id: "site",
        label: `Site: ${site.name}`,
        kind: "site",
        polygons: multiPolygonCoordinates(site.geometry),
      },
      ...[...groups.entries()].map(([key, group]) => ({
        id: `footprint-${key.length}-${group.ids[0]}`,
        label: `Scene footprint (${group.ids.length} scene${group.ids.length === 1 ? "" : "s"})`,
        kind: group.selected ? ("footprint-selected" as const) : ("footprint" as const),
        polygons: group.polygons,
      })),
    ];
  }, [search.scenes, site, selectedBefore, selectedAfter]);

  return (
    <Stack spacing={3}>
      <Box>
        <Link component={RouterLink} to="/sites">
          All sites
        </Link>
        <Typography variant="h4" component="h1">
          {site.name}
        </Typography>
        <Typography>{site.description ?? "No description."}</Typography>
        <Typography variant="body2">
          Area {formatArea(site.areaSquareMeters)} (geodesic, WGS84). Created{" "}
          {formatUtc(site.createdAt)}.
        </Typography>
      </Box>

      <Box>
        <GeoMap layers={layers} label={`Map of ${site.name} and scene footprints`} />
        <Typography variant="caption">
          Blue: the site. Dashed grey: scene footprints; orange: footprints of the selected scenes.
          The satellite basemap is optional (checkbox below the map); without it the map works
          offline.
        </Typography>
        <GeometryText polygons={multiPolygonCoordinates(site.geometry)} caption={site.name} />
      </Box>

      <SceneSearchPanel key={location.search} site={site} search={search} />
      <StartComparison site={site} scenes={search.scenes} />

      <Box component="section" aria-labelledby="recent-heading">
        <Typography variant="h5" component="h2" id="recent-heading">
          Recent comparisons
        </Typography>
        {site.recentComparisons.length === 0 ? (
          <Alert severity="info" icon={false}>
            No comparisons for this site yet.
          </Alert>
        ) : (
          <ul>
            {site.recentComparisons.map((comparison) => (
              <li key={comparison.id}>
                <RouterLink to={`/comparisons/${comparison.id}`}>
                  {formatDateOnly(comparison.beforeAcquiredAt)} to{" "}
                  {formatDateOnly(comparison.afterAcquiredAt)}
                </RouterLink>{" "}
                <DataModeBadge mode={comparison.dataMode} />
              </li>
            ))}
          </ul>
        )}
      </Box>
    </Stack>
  );
}
