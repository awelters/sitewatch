import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vite-plus/test";
import { ConfigContext, defaultConfig } from "../../app/config";
import type { DataMode } from "../../generated/api";
import { GeoMap, type MapLayer } from "./GeoMap";

const layers: MapLayer[] = [
  {
    id: "site",
    label: "Site",
    kind: "site",
    polygons: [
      [
        [
          [-93.305, 44.947],
          [-93.295, 44.947],
          [-93.295, 44.953],
          [-93.305, 44.953],
          [-93.305, 44.947],
        ],
      ],
    ],
  },
];

function renderMap(dataMode: DataMode) {
  return render(
    <ConfigContext.Provider value={{ ...defaultConfig, dataMode }}>
      <GeoMap layers={layers} label="Test map" />
    </ConfigContext.Provider>,
  );
}

const tiles = () => document.querySelectorAll(".leaflet-tile-pane img");

describe("GeoMap basemap", () => {
  it("is off for the synthetic demo, so it works offline and sends no locations", () => {
    renderMap("synthetic_demo");
    expect(screen.getByRole("checkbox", { name: /Show satellite basemap/ })).not.toBeChecked();
    expect(tiles()).toHaveLength(0);
    expect(document.body.innerHTML).not.toContain("arcgisonline.com/");
  });

  it("is on by default for other data modes and can be switched off", async () => {
    renderMap("planet_sandbox");
    const box = screen.getByRole("checkbox", { name: /Show satellite basemap/ });
    expect(box).toBeChecked();
    expect(document.querySelector(".leaflet-control-attribution")?.innerHTML).toContain("Esri");
    await userEvent.click(box);
    expect(box).not.toBeChecked();
    expect(document.querySelector(".leaflet-control-attribution")?.innerHTML).not.toContain("Esri");
  });

  it("can be switched on in the synthetic demo", async () => {
    renderMap("synthetic_demo");
    await userEvent.click(screen.getByRole("checkbox", { name: /Show satellite basemap/ }));
    expect(document.querySelector(".leaflet-control-attribution")?.innerHTML).toContain("Esri");
  });
});
