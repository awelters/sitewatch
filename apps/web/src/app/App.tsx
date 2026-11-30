import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import CssBaseline from "@mui/material/CssBaseline";
import Link from "@mui/material/Link";
import Typography from "@mui/material/Typography";
import { lazy, Suspense, useState, type ReactNode } from "react";
import { Provider } from "react-redux";
import { BrowserRouter, Link as RouterLink, Navigate, Route, Routes } from "react-router";
import { ComparisonPage } from "../features/comparison/ComparisonPage";
import { CreateSitePage } from "../features/sites/CreateSitePage";
import { SiteDetailPage } from "../features/sites/SiteDetailPage";
import { SiteListPage } from "../features/sites/SiteListPage";
import { retryPolicy } from "../lib/api/queries";
import { createAppStore, type AppStore } from "../state/store";
import { ConfigContext, defaultConfig, type AppConfig } from "./config";
import { Layout } from "./Layout";

export function createQueryClient(overrides: { retry?: boolean } = {}): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: overrides.retry === false ? false : retryPolicy,
        // Data is refreshed on demand and by explicit retry; focus refetches would also re-run searches.
        refetchOnWindowFocus: false,
        staleTime: 30_000,
      },
    },
  });
}

interface ProvidersProps {
  children: ReactNode;
  queryClient?: QueryClient;
  store?: AppStore;
  config?: Partial<AppConfig>;
}

/** Everything the screens need except the router, so tests can supply their own. */
export function AppProviders({ children, queryClient, store, config }: ProvidersProps) {
  const [defaultClient] = useState(() => createQueryClient());
  const [defaultStore] = useState(() => createAppStore());
  return (
    <ConfigContext.Provider value={{ ...defaultConfig, ...config }}>
      <Provider store={store ?? defaultStore}>
        <QueryClientProvider client={queryClient ?? defaultClient}>
          <CssBaseline />
          {children}
        </QueryClientProvider>
      </Provider>
    </ConfigContext.Provider>
  );
}

function NotFoundPage() {
  return (
    <>
      <Typography variant="h4" component="h1">
        Page not found
      </Typography>
      <Link component={RouterLink} to="/sites">
        Go to the site list
      </Link>
    </>
  );
}

export function AppRoutes() {
  return (
    <Routes>
      <Route element={<Layout />}>
        <Route index element={<Navigate to="/sites" replace />} />
        <Route path="sites" element={<SiteListPage />} />
        <Route path="sites/new" element={<CreateSitePage />} />
        <Route path="sites/:siteId" element={<SiteDetailPage />} />
        <Route path="comparisons/:comparisonId" element={<ComparisonPage />} />
        <Route path="*" element={<NotFoundPage />} />
      </Route>
    </Routes>
  );
}

// Loaded only in development builds; production bundles contain no devtools code.
const QueryDevtools = import.meta.env.DEV
  ? lazy(async () => {
      const { ReactQueryDevtools } = await import("@tanstack/react-query-devtools");
      return { default: ReactQueryDevtools };
    })
  : null;

export function App() {
  const [client] = useState(() => createQueryClient());
  return (
    <AppProviders queryClient={client}>
      <BrowserRouter>
        <AppRoutes />
      </BrowserRouter>
      {QueryDevtools && (
        <Suspense fallback={null}>
          <QueryDevtools client={client} buttonPosition="bottom-left" />
        </Suspense>
      )}
    </AppProviders>
  );
}
