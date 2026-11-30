import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableContainer from "@mui/material/TableContainer";
import TableHead from "@mui/material/TableHead";
import TableRow from "@mui/material/TableRow";
import Typography from "@mui/material/Typography";
import { formatCoordinate } from "../../lib/format";
import { bboxOf, type MultiPolygonCoordinates } from "../../lib/geo/geometry";

const MAX_ROWS = 100;

/** Text alternative to the map: bounding box plus the boundary vertices in a table. */
export function GeometryText({
  polygons,
  caption,
}: {
  polygons: MultiPolygonCoordinates;
  caption: string;
}) {
  const box = bboxOf(polygons);
  const rows: { polygon: number; ring: number; index: number; lon: number; lat: number }[] = [];
  let total = 0;
  polygons.forEach((polygon, p) =>
    polygon.forEach((ring, r) =>
      ring.forEach(([lon, lat], i) => {
        total += 1;
        if (rows.length < MAX_ROWS)
          rows.push({ polygon: p + 1, ring: r + 1, index: i + 1, lon, lat });
      }),
    ),
  );
  return (
    <details>
      <summary>Text alternative: coordinates for {caption}</summary>
      {box && (
        <Typography variant="body2" sx={{ my: 1 }}>
          Bounding box: west {formatCoordinate(box.west)}, south {formatCoordinate(box.south)}, east{" "}
          {formatCoordinate(box.east)}, north {formatCoordinate(box.north)} (WGS84 degrees).{" "}
          {polygons.length} polygon{polygons.length === 1 ? "" : "s"}, {total} positions.
        </Typography>
      )}
      <TableContainer>
        <Table size="small">
          <caption>Boundary positions (longitude, latitude)</caption>
          <TableHead>
            <TableRow>
              <TableCell>Polygon</TableCell>
              <TableCell>Ring</TableCell>
              <TableCell>#</TableCell>
              <TableCell>Longitude</TableCell>
              <TableCell>Latitude</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {rows.map((row) => (
              <TableRow key={`${row.polygon}-${row.ring}-${row.index}`}>
                <TableCell>{row.polygon}</TableCell>
                <TableCell>{row.ring}</TableCell>
                <TableCell>{row.index}</TableCell>
                <TableCell>{formatCoordinate(row.lon)}</TableCell>
                <TableCell>{formatCoordinate(row.lat)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </TableContainer>
      {total > MAX_ROWS && (
        <Typography variant="caption">
          Showing the first {MAX_ROWS} of {total} positions.
        </Typography>
      )}
    </details>
  );
}
