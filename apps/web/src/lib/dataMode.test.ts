import { describe, expect, it } from "vite-plus/test";
import { configuredDataMode, dataModeLabel } from "./dataMode";

describe("data mode", () => {
  it("defaults to the synthetic demo when no mode is configured", () => {
    expect(configuredDataMode(undefined)).toBe("synthetic_demo");
  });

  it("does not select a live mode for an unrecognized value", () => {
    expect(configuredDataMode("live")).toBe("synthetic_demo");
  });

  it("accepts the backend spellings and the explicit modes", () => {
    expect(configuredDataMode("fake")).toBe("synthetic_demo");
    expect(configuredDataMode("planet_sandbox")).toBe("planet_sandbox");
    expect(configuredDataMode("public")).toBe("public_imagery");
  });

  it("labels synthetic data as not satellite imagery", () => {
    expect(dataModeLabel("synthetic_demo")).toBe("Demo data, not satellite imagery");
  });
});
