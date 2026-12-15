import { defineConfig } from "vitest/config";
import path from "node:path";

// Component tests: the shared pieces in src/components/ui rendered in a DOM, driven the way a person would.
// The plain helpers have their own node tests (npm test); the pages are covered by the browser suite.
export default defineConfig({
  resolve: { alias: { "@": path.resolve(__dirname, "src") } },
  test: { environment: "jsdom", include: ["test/components/**/*.test.tsx"], globals: false, restoreMocks: true },
});
