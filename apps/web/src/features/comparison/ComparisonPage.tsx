import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import CircularProgress from "@mui/material/CircularProgress";
import Link from "@mui/material/Link";
import Stack from "@mui/material/Stack";
import ToggleButton from "@mui/material/ToggleButton";
import ToggleButtonGroup from "@mui/material/ToggleButtonGroup";
import Typography from "@mui/material/Typography";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useMemo } from "react";
import { Link as RouterLink, useParams } from "react-router";
import { useConfig } from "../../app/config";
import { DataModeBadge } from "../../components/DataModeBadge";
import { ErrorState } from "../../components/ErrorState";
import type { Comparison } from "../../generated/api";
import { comparisonOptions, jobOptions, siteOptions } from "../../lib/api/queries";
import { formatDateOnly } from "../../lib/format";
import { bboxToPolygon, multiPolygonCoordinates } from "../../lib/geo/geometry";
import { panelViewChanged, type PanelView } from "../../state/comparisonUiSlice";
import { useAppDispatch, useAppSelector } from "../../state/store";
import { GeoMap, type MapLayer } from "../map/GeoMap";
import { ReviewSection } from "../reviews/ReviewSection";
import { ImagePanel } from "./ImagePanel";
import { JobProgress } from "./JobProgress";
import { ProvenanceCard } from "./ProvenanceCard";

export function ComparisonPage() {
  const { comparisonId = "" } = useParams();
  const { pollIntervalMs } = useConfig();
  const comparison = useQuery(comparisonOptions(comparisonId));
  const jobId = comparison.data?.jobId;
  const job = useQuery({
    ...jobOptions(jobId ?? "", pollIntervalMs),
    enabled: jobId !== undefined,
  });

  // The artifacts only exist once the job has succeeded, so reload the comparison at that point.
  const succeeded = job.data?.state === "succeeded";
  const artifactCount = comparison.data?.artifacts.length ?? 0;
  const { refetch } = comparison;
  useEffect(() => {
    if (succeeded && artifactCount === 0) void refetch();
  }, [succeeded, artifactCount, refetch]);

  if (comparison.isPending) {
    return (
      <Box role="status" sx={{ display: "flex", gap: 2 }}>
        <CircularProgress size={24} aria-hidden="true" />
        <Typography>Loading comparison…</Typography>
      </Box>
    );
  }
  if (comparison.isError) {
    return (
      <ErrorState
        error={comparison.error}
        subject="Loading the comparison"
        onRetry={() => void comparison.refetch()}
      />
    );
  }
  const data = comparison.data;

  return (
    <Stack spacing={3}>
      <Box>
        <Link component={RouterLink} to={`/sites/${data.siteId}`}>
          Back to the site
        </Link>
        <Typography variant="h4" component="h1">
          Comparison: {formatDateOnly(data.beforeScene.acquiredAt)} to{" "}
          {formatDateOnly(data.afterScene.acquiredAt)}
        </Typography>
        <DataModeBadge mode={data.dataMode} />
      </Box>

      <JobProgress query={job} pollIntervalMs={pollIntervalMs} />

      {succeeded && data.artifacts.length > 0 && <Results comparison={data} />}
      {succeeded && data.artifacts.length === 0 && !comparison.isFetching && (
        <Alert
          severity="warning"
          data-testid="no-images"
          action={
            <Button color="inherit" size="small" onClick={() => void comparison.refetch()}>
              Reload
            </Button>
          }
        >
          The job finished but no rendered images were returned.
        </Alert>
      )}

      <ProvenanceCard comparison={data} />

      {succeeded && <ReviewSection comparison={data} />}
    </Stack>
  );
}

function Results({ comparison }: { comparison: Comparison }) {
  const dispatch = useAppDispatch();
  const panelView = useAppSelector((state) => state.comparisonUi.panelView);
  const site = useQuery(siteOptions(comparison.siteId));
  const before = comparison.artifacts.find((a) => a.role === "before");
  const after = comparison.artifacts.find((a) => a.role === "after");

  const layers = useMemo<MapLayer[]>(() => {
    if (!site.data) return [];
    const result: MapLayer[] = [
      {
        id: "site",
        label: `Site: ${site.data.name}`,
        kind: "site",
        polygons: multiPolygonCoordinates(site.data.geometry),
      },
    ];
    for (const artifact of comparison.artifacts) {
      result.push({
        id: `bounds-${artifact.role}`,
        label: `Bounds of the ${artifact.role} image`,
        kind: "bounds",
        polygons: multiPolygonCoordinates(bboxToPolygon(artifact.bounds)),
      });
    }
    return result;
  }, [site.data, comparison.artifacts]);

  return (
    <Stack spacing={2} component="section" aria-labelledby="images-heading">
      <Typography variant="h5" component="h2" id="images-heading">
        Images
      </Typography>
      <ToggleButtonGroup
        exclusive
        size="small"
        aria-label="Image panels"
        value={panelView}
        onChange={(_event, value: PanelView | null) => value && dispatch(panelViewChanged(value))}
      >
        <ToggleButton value="both">Both</ToggleButton>
        <ToggleButton value="before">Before only</ToggleButton>
        <ToggleButton value="after">After only</ToggleButton>
      </ToggleButtonGroup>
      <Box
        sx={{
          display: "grid",
          gap: 3,
          gridTemplateColumns:
            panelView === "both" ? "repeat(auto-fit, minmax(260px, 1fr))" : "minmax(260px, 1fr)",
        }}
      >
        {before && panelView !== "after" && <ImagePanel artifact={before} title="Before" />}
        {after && panelView !== "before" && <ImagePanel artifact={after} title="After" />}
      </Box>
      <Typography variant="caption">
        Each image has its own panel and keeps its shape. They are not laid over the map; the map
        outlines where the image bounds fall.
      </Typography>
      {layers.length > 0 && (
        <GeoMap layers={layers} label="Map of the site and the bounds of the rendered images" />
      )}
    </Stack>
  );
}
