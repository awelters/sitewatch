import Stack from "@mui/material/Stack";
import Typography from "@mui/material/Typography";
import { DataModeBadge } from "../../components/DataModeBadge";
import type { Comparison, Scene } from "../../generated/api";
import { formatSceneCloud, formatUtc } from "../../lib/format";

function SceneLine({ label, scene }: { label: string; scene: Scene }) {
  return (
    <li>
      {label}: {scene.itemId}, acquired {formatUtc(scene.acquiredAt)}, whole-scene cloud cover{" "}
      {formatSceneCloud(scene.cloudCoverPercent)}
    </li>
  );
}

/** Dataset attribution and licence are shown with every comparison, as the data licence requires. */
export function ProvenanceCard({ comparison }: { comparison: Comparison }) {
  const { provenance: p, renderParameters: r } = comparison;
  return (
    <Stack
      spacing={1}
      component="section"
      aria-labelledby="provenance-heading"
      data-testid="provenance"
    >
      <Typography variant="h5" component="h2" id="provenance-heading">
        Provenance
      </Typography>
      <Stack direction="row" spacing={1}>
        <DataModeBadge mode={p.dataMode} />
      </Stack>
      <Typography data-testid="attribution">{p.attribution}</Typography>
      <dl style={{ margin: 0 }}>
        <dt>Licence</dt>
        <dd>{p.license}</dd>
        <dt>Provider and collection</dt>
        <dd>
          {p.provider} / {p.collection}
        </dd>
        <dt>Mosaicking</dt>
        <dd>{p.mosaicking ?? "Not applicable or not known"}</dd>
        <dt>Source items actually used</dt>
        <dd>{p.sourceItemIds.length > 0 ? p.sourceItemIds.join(", ") : "None recorded"}</dd>
        <dt>Render</dt>
        <dd>
          {r.width} x {r.height} px, {r.bandCombination.replace("_", " ")}
        </dd>
        <dt>Rendered at</dt>
        <dd>{p.renderedAt ? formatUtc(p.renderedAt) : "Not rendered yet"}</dd>
      </dl>
      <ul style={{ margin: 0 }}>
        <SceneLine label="Before" scene={comparison.beforeScene} />
        <SceneLine label="After" scene={comparison.afterScene} />
      </ul>
      <Typography variant="caption">
        Whole-scene cloud cover is not the share of the site that is clear. Acquisition times are
        when the imagery was captured; the render time is separate.
      </Typography>
    </Stack>
  );
}
