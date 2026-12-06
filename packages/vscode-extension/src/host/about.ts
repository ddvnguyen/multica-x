import * as fs from "node:fs";
import * as path from "node:path";
import type * as vscode from "vscode";

/**
 * About Multica (M-743 slice 4): the stamped VSIX version plus the full MMX
 * tag with the SHA the version omits.
 *
 * The VSIX version carries no SHA (month names do not sort as semver
 * prerelease text), so the commit lives in `dist/webview/manifest.json`
 * (`scripts/package.sh --vsix` writes the `mmx-version.mjs` payload there).
 * With no manifest the build is unstamped and says so — an About row that
 * invents a commit would be worse than none.
 */

export interface BuildManifest {
  version?: string;
  stamp?: string;
  utc?: string;
  sha?: string;
}

/** Read the manifest `package.sh` wrote beside the webview bundle, if any. */
export function readBuildManifest(extensionPath: string): BuildManifest | null {
  try {
    const raw = fs.readFileSync(path.join(extensionPath, "dist", "webview", "manifest.json"), "utf8");
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null) return null;
    const { version, stamp, utc, sha } = parsed as Record<string, unknown>;
    if (typeof stamp !== "string" || typeof sha !== "string") return null;
    return {
      ...(typeof version === "string" ? { version } : {}),
      stamp,
      ...(typeof utc === "string" ? { utc } : {}),
      sha,
    };
  } catch {
    return null;
  }
}

export function aboutLines(version: string, manifest: BuildManifest | null): {
  message: string;
  log: string;
} {
  const clean = version.trim() === "" ? "0.0.0" : version.trim();
  if (manifest === null) {
    return {
      message: `Multica ${clean} (unstamped build)`,
      log: `multica: ${clean} (unstamped build: no dist/webview/manifest.json)`,
    };
  }
  const stamp = manifest.stamp ?? clean;
  const sha = manifest.sha ?? "unknown";
  const utc = manifest.utc !== undefined ? ` · ${manifest.utc}` : "";
  return {
    message: `Multica ${stamp} · ${sha}${utc}`,
    log: `multica: ${stamp} · ${sha}${utc}`,
  };
}

export async function showVersion(
  vscodeApi: typeof vscode,
  context: vscode.ExtensionContext,
  log: { appendLine: (message: string) => void; show: (preserveFocus?: boolean) => void },
): Promise<void> {
  const packageJSON = context.extension.packageJSON as { version?: string };
  const version = String(packageJSON.version ?? "0.0.0");
  const manifest = readBuildManifest(context.extensionPath);
  const about = aboutLines(version, manifest);
  log.appendLine(about.log);
  log.show(true);
  await vscodeApi.window.showInformationMessage(about.message);
}
