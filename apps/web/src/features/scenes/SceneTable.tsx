import Button from "@mui/material/Button";
import Stack from "@mui/material/Stack";
import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableContainer from "@mui/material/TableContainer";
import TableHead from "@mui/material/TableHead";
import TableRow from "@mui/material/TableRow";
import Typography from "@mui/material/Typography";
import { useMemo } from "react";
import type { Scene, SiteDetail } from "../../generated/api";
import { formatCoverage, formatSceneCloud, formatUtc } from "../../lib/format";
import { footprintCoverage, multiPolygonCoordinates } from "../../lib/geo/geometry";
import type { SceneRole } from "../../state/comparisonUiSlice";

interface SceneTableProps {
  site: SiteDetail;
  scenes: Scene[];
  beforeSceneId: string | null;
  afterSceneId: string | null;
  onSelect: (role: SceneRole, sceneId: string) => void;
}

/**
 * Tabular view of the search results; it is also the text alternative to the footprint map. Scene
 * cloud cover is one whole-scene number and is NOT the clear share of the site, so footprint
 * coverage and cloud cover are separate columns.
 */
export function SceneTable({
  site,
  scenes,
  beforeSceneId,
  afterSceneId,
  onSelect,
}: SceneTableProps) {
  const coverage = useMemo(() => {
    const sitePolygons = multiPolygonCoordinates(site.geometry);
    return new Map(
      scenes.map((scene) => [
        scene.id,
        footprintCoverage(sitePolygons, multiPolygonCoordinates(scene.footprint)),
      ]),
    );
  }, [site.geometry, scenes]);

  return (
    <TableContainer tabIndex={0} role="region" aria-label="Scenes found (scrollable)">
      <Table size="small" aria-label="Scenes found for this site" data-testid="scene-table">
        <caption>Scenes found, oldest first. Times are acquisition times in UTC.</caption>
        <TableHead>
          <TableRow>
            <TableCell>Acquired</TableCell>
            <TableCell>Footprint coverage of site (estimate)</TableCell>
            <TableCell>Scene cloud cover (whole scene)</TableCell>
            <TableCell>Source</TableCell>
            <TableCell>Compare</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {scenes.map((scene) => {
            const when = formatUtc(scene.acquiredAt);
            const isBefore = scene.id === beforeSceneId;
            const isAfter = scene.id === afterSceneId;
            return (
              <TableRow
                key={scene.id}
                selected={isBefore || isAfter}
                data-testid={`scene-row-${scene.itemId}`}
              >
                <TableCell>
                  <time dateTime={scene.acquiredAt}>{when}</time>
                </TableCell>
                <TableCell>{formatCoverage(coverage.get(scene.id) ?? null)}</TableCell>
                <TableCell data-testid="scene-cloud">
                  {formatSceneCloud(scene.cloudCoverPercent)}
                  {scene.cloudCoverPercent === null && (
                    <Typography variant="caption" component="span" sx={{ display: "block" }}>
                      The provider gave no value
                    </Typography>
                  )}
                </TableCell>
                <TableCell>
                  {scene.provider} / {scene.collection}
                  <Typography variant="caption" component="span" sx={{ display: "block" }}>
                    {scene.itemId}
                  </Typography>
                </TableCell>
                <TableCell>
                  <Stack direction="row" spacing={1}>
                    <Button
                      size="small"
                      variant={isBefore ? "contained" : "outlined"}
                      aria-pressed={isBefore}
                      aria-label={`Use ${scene.itemId} acquired ${when} as before`}
                      onClick={() => onSelect("before", scene.id)}
                    >
                      Before
                    </Button>
                    <Button
                      size="small"
                      variant={isAfter ? "contained" : "outlined"}
                      aria-pressed={isAfter}
                      aria-label={`Use ${scene.itemId} acquired ${when} as after`}
                      onClick={() => onSelect("after", scene.id)}
                    >
                      After
                    </Button>
                  </Stack>
                </TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    </TableContainer>
  );
}
