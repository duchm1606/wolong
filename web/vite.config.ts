/// <reference types="vitest/config" />
import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { createProxyHandler, resolveApiTarget } from "./proxy.mjs";

/**
 * Same-origin /v1/* reverse proxy for `vite` (dev) and `vite preview`. The very
 * same handler backs `server.mjs`, so SSE (/v1/view/events) is forwarded
 * unbuffered everywhere and the browser never needs CORS on `wolong serve`.
 */
function wolongProxy(): Plugin {
  const handler = createProxyHandler({ target: resolveApiTarget(process.env.WOLONG_API) });
  const mount = (use: (fn: (req: import("node:http").IncomingMessage, res: import("node:http").ServerResponse, next: () => void) => void) => unknown) =>
    use((req, res, next) => {
      if (req.url && (req.url === "/v1" || req.url.startsWith("/v1/") || req.url.startsWith("/v1?"))) handler(req, res);
      else next();
    });
  return {
    name: "wolong-v1-proxy",
    configureServer: (server) => void mount((fn) => server.middlewares.use(fn)),
    configurePreviewServer: (server) => void mount((fn) => server.middlewares.use(fn)),
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), wolongProxy()],
  build: { outDir: "dist", sourcemap: false },
  test: {
    environment: "jsdom",
    setupFiles: ["./src/test/setup.ts"],
    include: ["src/**/*.test.{ts,tsx}", "tests/**/*.test.{ts,tsx}"],
    css: false,
  },
});
