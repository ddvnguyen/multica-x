import { randomBytes } from "node:crypto";
import * as fs from "node:fs";
import * as path from "node:path";
import * as vscode from "vscode";
import type { BootPayload } from "../shared/protocol";

/**
 * Build a panel's HTML from the built webview bundle.
 *
 * Four things have to be true for the app to boot inside a webview: every
 * asset is addressed through `asWebviewUri` (the document's own origin cannot
 * read the extension's files), every script carries the nonce the CSP names,
 * lazy chunks loaded through `import()` reuse that nonce (M-761: pages and
 * the modal registry arrive after first paint), and the boot payload is
 * available before the module runs. Module scripts are deferred, so the
 * inline script in `<head>` lands first.
 */
export function renderWebviewHtml(
  webview: vscode.Webview,
  context: vscode.ExtensionContext,
  boot: BootPayload,
  entry = "index.html",
): string {
  const distUri = vscode.Uri.joinPath(context.extensionUri, "dist", "webview");
  const indexPath = path.join(context.extensionPath, "dist", "webview", entry);
  const nonce = randomBytes(16).toString("base64");

  let html = fs.readFileSync(indexPath, "utf8");
  html = html.replace(
    /(src|href)="(\.?\/[^"]+)"/g,
    (_match, attribute: string, reference: string) => {
      const asset = vscode.Uri.joinPath(distUri, reference.replace(/^\.?\//, ""));
      return `${attribute}="${webview.asWebviewUri(asset)}"`;
    },
  );
  html = html.replace(/<script /g, `<script nonce="${nonce}" `);

  const csp = [
    "default-src 'none'",
    `img-src ${webview.cspSource} blob: data: https:`,
    `media-src ${webview.cspSource} blob: data: https:`,
    `style-src ${webview.cspSource} 'unsafe-inline'`,
    `script-src 'nonce-${nonce}'`,
    `font-src ${webview.cspSource} data:`,
    "connect-src 'none'",
    "frame-src blob: data: https:",
  ].join("; ");

  const bootScript = `window.__MULTICA_BOOT__ = ${JSON.stringify(boot).replace(/</g, "\\u003c")};`;
  // Dynamic `import()` of a lazy chunk appends a `<script>` without a nonce,
  // which `script-src 'nonce-…'` blocks. Vite stamps `__VITE_PRELOAD__` only
  // when `modulePreload` is on (ours is off: the host owns the script tags),
  // so set the nonce the bundler reads at runtime: rolldown-vite inlines
  // `document.nonce` lookups, and esbuild-injected chunks read
  // `window.__esbuild_nonce__` — cover both before any module runs.
  const nonceScript = [
    `window.__esbuild_nonce__=${JSON.stringify(nonce)};`,
    `if("nonce" in document){try{document.nonce=${JSON.stringify(nonce)};}catch(e){}}`,
  ].join("");
  const withBoot = injectAt(
    html,
    "<head>",
    `<head>\n<meta http-equiv="Content-Security-Policy" content="${csp};" />\n<script nonce="${nonce}">${bootScript}${nonceScript}</script>`,
  );
  return injectAt(
    withBoot,
    "</body>",
    `<script nonce="${nonce}">${THEME_SCRIPT}</script></body>`,
  );
}

/**
 * Insert `content` at the first `marker`. The replacement is a function so
 * `$&`, `$'` and friends in stored values (drafts) stay literal instead of
 * being expanded by `String.replace`.
 */
export function injectAt(html: string, marker: string, content: string): string {
  return html.replace(marker, () => content);
}

/**
 * VS Code puts the theme on `body` after the document loads, and toggles it
 * live. The app's own tokens switch on `.dark`, so mirror the editor's class.
 */
const THEME_SCRIPT = `(function () {
  var root = document.documentElement;
  function apply() {
    var dark = document.body.classList.contains("vscode-dark") ||
      document.body.classList.contains("vscode-high-contrast");
    root.classList.toggle("dark", dark);
  }
  apply();
  new MutationObserver(apply).observe(document.body, {
    attributes: true,
    attributeFilter: ["class"],
  });
})();`;
