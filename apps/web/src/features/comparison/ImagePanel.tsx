import Stack from "@mui/material/Stack";
import Typography from "@mui/material/Typography";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { ErrorState } from "../../components/ErrorState";
import type { Artifact } from "../../generated/api";
import { artifactOptions } from "../../lib/api/queries";
import { formatCoordinate, formatUtc } from "../../lib/format";

function useObjectUrl(blob: Blob | undefined): string | null {
  const [url, setUrl] = useState<string | null>(null);
  useEffect(() => {
    if (!blob) {
      setUrl(null);
      return undefined;
    }
    const created = URL.createObjectURL(blob);
    setUrl(created);
    return () => URL.revokeObjectURL(created);
  }, [blob]);
  return url;
}

const MAX_DISPLAY_SCALE = 4;

/**
 * One rendered image in its own panel. The image keeps its own aspect ratio and is never
 * stretched to fill a box or to a map: the artifact is georeferenced by its bounds only, and
 * those bounds are printed beside it.
 */
export function ImagePanel({ artifact, title }: { artifact: Artifact; title: string }) {
  const query = useQuery(artifactOptions(artifact.id));
  const src = useObjectUrl(query.data);
  const { bounds } = artifact;

  return (
    <Stack
      component="figure"
      spacing={1}
      sx={{ m: 0 }}
      data-testid={`image-panel-${artifact.role}`}
    >
      <Typography variant="h6" component="h3">
        {title}
      </Typography>
      <Typography variant="body2">Acquired {formatUtc(artifact.acquiredAt)}</Typography>
      {query.isPending && (
        <Typography role="status" variant="body2">
          Loading image…
        </Typography>
      )}
      {query.isError && (
        <ErrorState
          error={query.error}
          subject={`${title} image`}
          onRetry={() => void query.refetch()}
        />
      )}
      {src && (
        <img
          src={src}
          alt={`${title} rendered image, acquired ${formatUtc(artifact.acquiredAt)}`}
          width={artifact.width}
          height={artifact.height}
          style={{
            width: "100%",
            height: "auto",
            maxWidth: artifact.width * MAX_DISPLAY_SCALE,
            aspectRatio: `${artifact.width} / ${artifact.height}`,
            objectFit: "contain",
            imageRendering: "pixelated",
            border: "1px solid #bdbdbd",
          }}
        />
      )}
      <Typography
        component="figcaption"
        variant="caption"
        data-testid={`image-caption-${artifact.role}`}
      >
        {artifact.width} x {artifact.height} px, {artifact.crs}. Bounds: west{" "}
        {formatCoordinate(bounds.west)}, south {formatCoordinate(bounds.south)}, east{" "}
        {formatCoordinate(bounds.east)}, north {formatCoordinate(bounds.north)}. SHA-256{" "}
        <code title={artifact.sha256}>{artifact.sha256.slice(0, 12)}…</code>
      </Typography>
    </Stack>
  );
}
