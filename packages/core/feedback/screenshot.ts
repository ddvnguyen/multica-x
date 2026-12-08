/**
 * Report screenshot capture for the report-issue flow (M-789 S2).
 *
 * html-to-image (MIT, ~300 KB, lazy-imported at click time so it never
 * enters the initial bundle) renders a DOM subtree to PNG via SVG
 * foreignObject + canvas rasterization. Fidelity per host (probed in the
 * S2 brief):
 *
 * - browser: full fidelity of the captured subtree (baseline).
 * - dsh island: good inside the island shadow root (open mode); popups and
 *   dialogs live in a separate shadow tree (popup-seat) and will be blank.
 * - portal iframe: app content fine; portal shell chrome outside the iframe
 *   never captured.
 * - vscode webview / code-server: webview document only; IDE chrome never
 *   captured; remote images without CORS may blank.
 * - canvases/video/WebGL anywhere: blank or poster frame unless same-origin
 *   with CORS — a known html-to-image limit, not a bug in this code.
 *
 * Capture target is the report modal's own host subtree (the dialog node),
 * never `document`: in the dsh island a document-level capture from inside
 * the shadow root would miss the page or throw. On any failure the capture
 * resolves null and the report submits without a screenshot — the modal says
 * so in its copy ("screenshot attached" only on success).
 */

export interface ReportScreenshot {
  blob: Blob;
  width: number;
  height: number;
}

/** Max edge after downscale; keeps the PNG under the 5 MiB server cap. */
const MAX_EDGE = 1600;

function downscale(
  width: number,
  height: number,
): { width: number; height: number } {
  const edge = Math.max(width, height);
  if (edge <= MAX_EDGE) return { width, height };
  const scale = MAX_EDGE / edge;
  return {
    width: Math.round(width * scale),
    height: Math.round(height * scale),
  };
}

/**
 * Capture `node` (default: the report dialog) as PNG. Resolves null when
 * the capture renders blank or fails — the caller submits without it.
 */
export async function captureReportScreenshot(
  node?: HTMLElement | null,
): Promise<ReportScreenshot | null> {
  if (typeof window === "undefined" || typeof document === "undefined") {
    return null;
  }
  const target =
    node ??
    document.querySelector<HTMLElement>('[role="dialog"]') ??
    document.documentElement;
  if (!target) return null;
  try {
    // Exception to static-import: html-to-image (~300 KB) loads only when the
    // user captures a screenshot. A static import would pull it into every
    // bundle that imports @multica/core/feedback (the rail, the modal).
    const { toPng } = await import("html-to-image");
    const rect = target.getBoundingClientRect();
    const { width, height } = downscale(
      Math.max(1, Math.round(rect.width)),
      Math.max(1, Math.round(rect.height)),
    );
    const dataUrl = await toPng(target, {
      pixelRatio: 1,
      canvasWidth: width,
      canvasHeight: height,
      cacheBust: false,
    });
    const res = await fetch(dataUrl);
    const blob = await res.blob();
    if (blob.size === 0 || blob.type !== "image/png") return null;
    return { blob, width, height };
  } catch {
    return null;
  }
}
