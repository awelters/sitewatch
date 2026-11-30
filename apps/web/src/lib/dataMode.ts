import type { DataMode } from "../generated/api";

const labels: Record<DataMode, string> = {
  synthetic_demo: "Demo data, not satellite imagery",
  planet_sandbox: "Planet Sandbox sample data",
  public_imagery: "Public imagery",
};

export function dataModeLabel(mode: DataMode): string {
  return labels[mode];
}

// Anything unrecognized falls back to the synthetic mode, never a live one. `fake` and `public`
// are the backend/Compose spellings (SITEWATCH_PLANET_MODE, VITE_SITEWATCH_DATA_MODE).
export function configuredDataMode(raw: string | undefined): DataMode {
  switch (raw) {
    case "planet_sandbox":
      return "planet_sandbox";
    case "public_imagery":
    case "public":
      return "public_imagery";
    default:
      return "synthetic_demo";
  }
}
