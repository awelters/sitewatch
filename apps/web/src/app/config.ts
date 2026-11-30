import { createContext, useContext } from "react";
import type { DataMode } from "../generated/api";
import { configuredDataMode } from "../lib/dataMode";

export interface AppConfig {
  /** Data mode this deployment is configured for; shown in the always-visible banner. */
  dataMode: DataMode;
  /** How often an unfinished job is polled. */
  pollIntervalMs: number;
}

export const defaultConfig: AppConfig = {
  dataMode: configuredDataMode(import.meta.env.VITE_SITEWATCH_DATA_MODE),
  pollIntervalMs: 1500,
};

export const ConfigContext = createContext<AppConfig>(defaultConfig);

export function useConfig(): AppConfig {
  return useContext(ConfigContext);
}
