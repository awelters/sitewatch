import type { QueryClient } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router";
import { AppProviders, AppRoutes, createQueryClient } from "../app/App";
import type { AppConfig } from "../app/config";
import { createAppStore, type AppStore } from "../state/store";

function LocationProbe() {
  const location = useLocation();
  return <output data-testid="location">{location.pathname + location.search}</output>;
}

/** Renders the real routes with fresh query, store and config; jobs are polled quickly. */
export function renderApp(
  initialPath: string,
  options: { config?: Partial<AppConfig>; queryClient?: QueryClient; store?: AppStore } = {},
) {
  const queryClient = options.queryClient ?? createQueryClient({ retry: false });
  const store = options.store ?? createAppStore();
  const user = userEvent.setup();
  const view = render(
    <AppProviders
      queryClient={queryClient}
      store={store}
      config={{ pollIntervalMs: 20, dataMode: "synthetic_demo", ...options.config }}
    >
      <MemoryRouter initialEntries={[initialPath]}>
        <AppRoutes />
        <LocationProbe />
      </MemoryRouter>
    </AppProviders>,
  );
  return { ...view, queryClient, store, user };
}
