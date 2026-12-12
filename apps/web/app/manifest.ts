import type { MetadataRoute } from "next";

/**
 * Installable web manifest. Start at /inbox so session-aware proxy routing
 * opens the workspace or login; the marketing host's root would open the landing
 * page even for a signed-in user.
 *
 * Portal note (M-404): inside the /p/<port>/ iframe the browser installs from
 * the top-level origin (portal.ddvnguyen.com), whose combined gateway worker
 * owns the "/" scope — the app manifest is install metadata there, not the
 * install itself. Users install from the direct lane URL instead
 * (http://127.0.0.1:3190 on lane z), where scope "/" matches. Asset paths
 * stay root-relative on purpose: the portal gateway rewrites them per
 * request, and the installed app at its own origin needs them unprefixed.
 *
 * Branding is the plain Multica brand. The lane z board (`:3190`) serves this
 * same default build; the MMX-branded second installable app was retired in
 * M-531 and its build switch removed in M-132. Standard icons share desktop
 * artwork. The maskable SVG supplies full-bleed artwork for launcher cropping;
 * regenerate raster sizes from those source assets.
 */

/** Launch path. Exported so manifest.test.ts can run it through the proxy. */
export const PWA_START_URL = "/inbox";

export default function manifest(): MetadataRoute.Manifest {
  return {
    id: "/",
    name: "Multica",
    short_name: "Multica",
    description:
      "The team workspace for coding agents — assign tasks, run recurring checks, and review every result together.",
    start_url: PWA_START_URL,
    scope: "/",
    display: "standalone",
    // Splash-screen colours. The runtime status bar is driven by the
    // per-scheme `<meta name="theme-color">` pair in app/layout.tsx, which the
    // manifest cannot express — these are the pre-launch fallback only.
    background_color: "#ffffff",
    theme_color: "#ffffff",
    categories: ["productivity"],
    icons: [
      {
        src: "/icons/icon-192.png",
        sizes: "192x192",
        type: "image/png",
        purpose: "any",
      },
      {
        src: "/icons/icon-512.png",
        sizes: "512x512",
        type: "image/png",
        purpose: "any",
      },
      {
        src: "/icons/icon-maskable-512.png",
        sizes: "512x512",
        type: "image/png",
        purpose: "maskable",
      },
    ],
    // Long-press actions on the installed launcher icon. Both are legacy
    // segments, so they resolve to the last workspace the same way start_url
    // does instead of needing a slug the manifest cannot know.
    shortcuts: [
      { name: "Inbox", url: "/inbox" },
      { name: "My Issues", url: "/my-issues" },
    ],
  };
}
