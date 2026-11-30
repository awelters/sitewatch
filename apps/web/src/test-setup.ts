import "@testing-library/jest-dom/vitest";
import { cleanup, configure } from "@testing-library/react";
import { afterEach } from "vite-plus/test";

// The first render in a file pays for MUI/emotion/Leaflet start-up under jsdom.
configure({ asyncUtilTimeout: 10_000 });
afterEach(() => cleanup());

// jsdom has no object URLs or layout; the app uses both for images and the map. Node-environment
// test files (no DOM) skip this.
if (typeof HTMLElement !== "undefined") {
  if (typeof URL.createObjectURL !== "function") {
    let counter = 0;
    URL.createObjectURL = () => `blob:test/${(counter += 1)}`;
    URL.revokeObjectURL = () => undefined;
  }
  for (const property of ["clientWidth", "clientHeight", "offsetWidth", "offsetHeight"] as const) {
    Object.defineProperty(HTMLElement.prototype, property, {
      configurable: true,
      get: () => (property.endsWith("Width") ? 600 : 320),
    });
  }
}
