import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The production build is embedded into the Go binary from web/dist.
// During development `npm run dev` proxies API calls to a local magic-bot.
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      "/api": "http://127.0.0.1:8765",
      "/v1": "http://127.0.0.1:8765",
      "/metrics": "http://127.0.0.1:8765",
      "/healthz": "http://127.0.0.1:8765",
    },
  },
  build: {
    outDir: "dist",
    assetsDir: "assets",
    sourcemap: false,
  },
});
