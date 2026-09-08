import { execSync } from "node:child_process";

/**
 * The dashboard's build identity.
 *
 * It is shown in the masthead and, more usefully, compared against the value the running
 * server reports from /version: a tab left open across a deploy is still running the old
 * bundle, and the mismatch is what lets it offer a reload instead of silently drifting.
 *
 * Sources, in order:
 *   1. MXS_BUILD_ID — what deploy/self-update.sh passes, the commit being deployed.
 *   2. The git SHA, when building from a checkout (local `npm run build`).
 *   3. A timestamp, so the value still changes per build where neither is available.
 *      The Docker build context is web/ alone, so it has no .git — production relies on
 *      (1) for a stable, meaningful id rather than falling through to here.
 *
 * It must change on every deploy and must NOT change when nothing was deployed, or the
 * banner either never fires or cries wolf.
 */
function resolveBuildId() {
  const explicit = process.env.MXS_BUILD_ID?.trim();
  if (explicit) return explicit.slice(0, 12);
  try {
    return execSync("git rev-parse --short=7 HEAD", {
      stdio: ["ignore", "pipe", "ignore"],
    })
      .toString()
      .trim();
  } catch {
    return `b${Date.now().toString(36)}`;
  }
}

const BUILD_ID = resolveBuildId();

/** @type {import('next').NextConfig} */
const nextConfig = {
  // Emit a self-contained server bundle (.next/standalone) for a small Docker image.
  output: "standalone",
  // Also the asset prefix for this build's chunks, so a deploy can't serve new HTML
  // against stale cached JS.
  generateBuildId: () => BUILD_ID,
  // Inlined into both bundles at build time. The server's copy is the deployed value;
  // the browser's copy is whatever build that tab loaded.
  env: { NEXT_PUBLIC_BUILD_ID: BUILD_ID },
};

export default nextConfig;
