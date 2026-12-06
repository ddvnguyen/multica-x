import type * as vscode from "vscode";

/**
 * About Multica (M-743 slice 4): the stamped VSIX version plus where the
 * matching commit is recorded.
 *
 * The VSIX version omits the short SHA (month names do not sort as semver
 * prerelease text), so the commit lives in the webview bundle's manifest
 * (`dist/webview/manifest.json`, written by `scripts/package.sh --vsix`)
 * and in the Output log line below. Install and rollback always use
 * `--force`; nothing relies on "newer wins".
 */
export function aboutLines(version: string): { message: string; log: string } {
  const clean = version.trim() === "" ? "0.0.0" : version.trim();
  return {
    message: `Multica ${clean} — Settings → Account shows the matching commit.`,
    log: `multica: ${clean} (see dist/webview/manifest.json for the stamped commit)`,
  };
}

export async function showVersion(
  vscodeApi: typeof vscode,
  log: { appendLine: (message: string) => void; show: (preserveFocus?: boolean) => void },
  version: string,
): Promise<void> {
  const about = aboutLines(version);
  log.appendLine(about.log);
  log.show(true);
  await vscodeApi.window.showInformationMessage(about.message);
}
