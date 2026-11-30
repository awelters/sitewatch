import { setupWorker } from "msw/browser";
import { createMockBackend } from "./backend";

declare global {
  interface Window {
    /** Fixture-mode controls for demos and E2E: `reset()` restores the seeded state. */
    __sitewatchMocks?: { reset: () => void };
  }
}

/** Starts the deterministic fixture backend in the browser (service worker). */
export async function startMocks(): Promise<void> {
  const backend = createMockBackend({ delayMs: 300 });
  const worker = setupWorker(...backend.handlers);
  await worker.start({
    onUnhandledFrame: "bypass",
    serviceWorker: { url: `${import.meta.env.BASE_URL}mockServiceWorker.js` },
  });
  window.__sitewatchMocks = { reset: backend.reset };
}
