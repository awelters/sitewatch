import react from "@vitejs/plugin-react";
import { defineConfig } from "vite-plus";

// Same-origin /api boundary; the browser never calls a Planet URL.
// Generated output (src/generated, from Orval) is derived: it is never reformatted or linted by
// hand, but it is still type-checked.
const apiTarget = process.env.SITEWATCH_API_PROXY_TARGET ?? "http://127.0.0.1:8000";

export default defineConfig({
  plugins: [react()],
  server: {
    host: "127.0.0.1",
    port: 5173,
    // The fixture-mode MSW handlers import synthetic data from the repository's fixtures/ folder.
    fs: { allow: ["../.."] },
    proxy: {
      "/api": {
        target: apiTarget,
        changeOrigin: false,
        rewrite: (path) => path.replace(/^\/api/, ""),
      },
    },
  },
  test: {
    environment: "jsdom",
    setupFiles: ["./src/test-setup.ts"],
    include: ["src/**/*.test.{ts,tsx}"],
    // MUI + Leaflet + user-event interactions are slow under jsdom.
    testTimeout: 30_000,
  },
  fmt: { ignorePatterns: ["src/generated/**", "public/mockServiceWorker.js"] },
  lint: {
    ignorePatterns: ["src/generated/**", "public/mockServiceWorker.js"],
    jsPlugins: [{ name: "vite-plus", specifier: "vite-plus/oxlint-plugin" }],
    rules: { "vite-plus/prefer-vite-plus-imports": "error" },
    options: { typeAware: true, typeCheck: true },
  },
});
