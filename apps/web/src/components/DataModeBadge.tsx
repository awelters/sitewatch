import Chip from "@mui/material/Chip";
import type { DataMode } from "../generated/api";
import { dataModeLabel } from "../lib/dataMode";

/** Per-result data mode. Synthetic results are always labelled as not satellite imagery. */
export function DataModeBadge({ mode }: { mode: DataMode }) {
  return (
    <Chip
      size="small"
      color={mode === "synthetic_demo" ? "warning" : "info"}
      variant="outlined"
      // MUI's default warning orange is 3.1:1 on white; this darker text meets WCAG AA (4.5:1).
      sx={mode === "synthetic_demo" ? { color: "#8a4b00", borderColor: "warning.main" } : undefined}
      label={dataModeLabel(mode)}
      data-testid="result-data-mode"
      data-data-mode={mode}
    />
  );
}
