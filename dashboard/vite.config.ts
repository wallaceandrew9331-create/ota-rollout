/// <reference types="vitest" />
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// In development the controller API is proxied so the dashboard always talks
// to its own origin, as it does behind nginx in Compose and Kubernetes.
const target = process.env.OTA_API ?? "http://localhost:8085";

export default defineConfig({
  plugins: [react()],
  server: { proxy: { "/api": { target } } },
  test: { environment: "jsdom" },
});
