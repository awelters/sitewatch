import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./app/App";

// Fixture mode: the whole app runs offline against deterministic MSW handlers (see src/mocks).
const mocksEnabled =
  import.meta.env.MODE === "mocks" || import.meta.env.VITE_SITEWATCH_MOCKS === "1";

async function start() {
  if (mocksEnabled) {
    const { startMocks } = await import("./mocks/browser");
    await startMocks();
  }
  createRoot(document.getElementById("root")!).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
}

void start();
