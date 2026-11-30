interface ImportMetaEnv {
  readonly VITE_SITEWATCH_DATA_MODE?: string;
  /** `1` runs the app against the deterministic MSW fixture handlers (also implied by `--mode mocks`). */
  readonly VITE_SITEWATCH_MOCKS?: string;
}

interface ImportMeta {
  readonly env: ImportMetaEnv;
}
