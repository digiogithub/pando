import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), "../..");

/** @type {import('next').NextConfig} */
const nextConfig = {
  // This example lives inside the Pando repository and links the SDK from
  // ../../sdk/typescript (file: dependency), which sits outside this directory.
  // Pin the workspace root to the repository root so Turbopack can resolve the
  // linked package instead of inferring a root from the nearest lockfile.
  outputFileTracingRoot: repoRoot,
  turbopack: { root: repoRoot },
  // The SDK ships ESM + CJS; nothing to transpile. Kept explicit so the example
  // still builds if the package is linked from source during development.
  transpilePackages: [],
};

export default nextConfig;
