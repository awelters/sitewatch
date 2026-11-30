import type { LatLngBoundsExpression, LatLngExpression } from "leaflet";
import "leaflet/dist/leaflet.css";
import Checkbox from "@mui/material/Checkbox";
import FormControlLabel from "@mui/material/FormControlLabel";
import { useEffect, useState } from "react";
import { MapContainer, Polygon, TileLayer, Tooltip, useMap } from "react-leaflet";
import { useConfig } from "../../app/config";
import { bboxOf, type MultiPolygonCoordinates } from "../../lib/geo/geometry";

/**
 * Plain domain geometry goes in (no Leaflet types leak out), so the engine can be replaced later.
 * The satellite basemap (Esri World Imagery) is optional: it is off for the synthetic demo (which
 * must work offline and must not send locations anywhere) and on by default for other data modes.
 * The checkbox says plainly that enabling it contacts Esri's tile servers, which then see the map
 * area being viewed. Rendered images are never draped over this map; they appear in their own
 * panels, and only their bounds are outlined here.
 */
const TILE_URL =
  "https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}";
const TILE_ATTRIBUTION =
  "Tiles &copy; Esri &mdash; Source: Esri, Maxar, Earthstar Geographics, and the GIS User Community";

export type MapLayerKind = "site" | "footprint" | "footprint-selected" | "bounds";

export interface MapLayer {
  id: string;
  label: string;
  kind: MapLayerKind;
  polygons: MultiPolygonCoordinates;
}

const styles: Record<MapLayerKind, { color: string; fillOpacity: number; dashArray?: string }> = {
  site: { color: "#1565c0", fillOpacity: 0.25 },
  footprint: { color: "#757575", fillOpacity: 0.03, dashArray: "4 4" },
  "footprint-selected": { color: "#ef6c00", fillOpacity: 0.06 },
  bounds: { color: "#2e7d32", fillOpacity: 0.1 },
};

function toLatLngs(polygons: MultiPolygonCoordinates): LatLngExpression[][][] {
  return polygons.map((polygon) => polygon.map((ring) => ring.map(([lon, lat]) => [lat, lon])));
}

function FitBounds({ bounds }: { bounds: LatLngBoundsExpression }) {
  const map = useMap();
  const key = JSON.stringify(bounds);
  useEffect(() => {
    map.fitBounds(bounds, { padding: [24, 24], maxZoom: 17 });
    // `key` is the stable value of `bounds`; the array identity changes every render.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [map, key]);
  return null;
}

export function GeoMap({ layers, label }: { layers: MapLayer[]; label: string }) {
  const { dataMode } = useConfig();
  const [showBasemap, setShowBasemap] = useState(dataMode !== "synthetic_demo");
  const box = bboxOf(layers.flatMap((layer) => layer.polygons));
  if (!box) return null;
  const bounds: LatLngBoundsExpression = [
    [box.south, box.west],
    [box.north, box.east],
  ];
  return (
    <div>
      <div role="region" aria-label={label} data-testid="geo-map" style={{ height: 320 }}>
        <MapContainer
          bounds={bounds}
          boundsOptions={{ padding: [24, 24] }}
          style={{ height: "100%", width: "100%", background: "#f5f5f5" }}
          scrollWheelZoom={false}
        >
          <FitBounds bounds={bounds} />
          {showBasemap && (
            <TileLayer
              url={TILE_URL}
              attribution={TILE_ATTRIBUTION}
              maxNativeZoom={18}
              maxZoom={19}
            />
          )}
          {layers.map((layer) => (
            <Polygon
              key={layer.id}
              positions={toLatLngs(layer.polygons)}
              pathOptions={styles[layer.kind]}
            >
              <Tooltip sticky>{layer.label}</Tooltip>
            </Polygon>
          ))}
        </MapContainer>
      </div>
      <FormControlLabel
        control={
          <Checkbox
            size="small"
            checked={showBasemap}
            onChange={(e) => setShowBasemap(e.target.checked)}
          />
        }
        label="Show satellite basemap (loads tiles from Esri, which sees the area you view)"
        slotProps={{ typography: { variant: "caption" } }}
      />
    </div>
  );
}
