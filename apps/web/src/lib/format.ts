const pad = (n: number) => String(n).padStart(2, "0");

/** `2022-06-14 17:10 UTC`; always UTC so the text never depends on the viewer's time zone. */
export function formatUtc(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())} ${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())} UTC`;
}

export function formatDateOnly(iso: string): string {
  return formatUtc(iso).slice(0, 10);
}

export function formatArea(squareMeters: number): string {
  if (squareMeters >= 1_000_000) return `${(squareMeters / 1_000_000).toFixed(2)} km²`;
  return `${Math.round(squareMeters).toLocaleString("en-US")} m²`;
}

/** Unknown cloud cover is `null`; it must never be displayed as 0. */
export function formatSceneCloud(percent: number | null): string {
  return percent === null ? "Unknown" : `${percent}%`;
}

export function formatCoverage(fraction: number | null): string {
  if (fraction === null) return "Not estimated";
  return `${Math.round(fraction * 100)}%`;
}

export function formatCoordinate(value: number): string {
  return value.toFixed(5);
}
