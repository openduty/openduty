import type { NextConfig } from "next";

// The UI is a static export served by the Go binary under /app, so a release is
// still one process and one artifact. All data comes from the REST API.
const nextConfig: NextConfig = {
  output: "export",
  basePath: "/app",
  trailingSlash: true,
  images: { unoptimized: true },
  turbopack: {
    rules: {
      "*.css": {
        loaders: ["@tailwindcss/turbopack"],
        as: "*.css",
      },
    },
  },
};

export default nextConfig;
