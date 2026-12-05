'use strict'
// Pure helpers shared by the extension host, the webview bridge and the tests.
// Nothing here may import `vscode` or touch the filesystem, so it can be
// require()d by plain `node --test` runs.

const posix = require('path').posix

// Directories the Freebuff UI loads from the runtime root with an absolute
// path. They are mirrored and rewritten to webview resource URLs.
const STATIC_ROOTS = ['assets', 'fonts', 'wallpapers', 'media']
const STATIC_PATH_RE = /^\/(assets|fonts|wallpapers|media)\//

function isRootRelative(value) {
  return typeof value === 'string' && value.charAt(0) === '/' && value.charAt(1) !== '/'
}

function normalizeStaticRef(ref) {
  if (typeof ref !== 'string') return null
  const clean = ref.split('#')[0].split('?')[0]
  if (clean.endsWith('/')) return null
  if (clean.includes('$') || clean.includes('{') || clean.includes('}')) return null
  return STATIC_PATH_RE.test(clean) ? clean : null
}

// Runs inside the webview (injected with Function#toString) and in tests.
function resolveRuntimeUrl(raw, runtimeOrigin) {
  if (typeof raw !== 'string') throw new Error('refused non-string address')
  if (raw.charAt(0) === '/' && raw.charAt(1) !== '/') return raw
  var url
  try {
    url = new URL(raw, runtimeOrigin + '/')
  } catch (e) {
    throw new Error('bad address: ' + raw)
  }
  if (url.origin !== runtimeOrigin) throw new Error('refused non-runtime address: ' + url.origin)
  return url.pathname + url.search
}

// Host-side guard: every bridged request must land on the selected runtime.
function resolveHostTarget(base, raw) {
  const origin = new URL(base).origin
  const url = new URL(String(raw), origin + '/')
  if (url.origin !== origin) throw new Error('refused non-runtime address: ' + url.origin)
  return url.toString()
}

// /assets/... refs in the HTML the runtime serves.
function refsFromHtml(html) {
  const out = new Set()
  const re = /(?:src|href)="(\/[^"]+)"/g
  let m
  while ((m = re.exec(html))) {
    const ref = normalizeStaticRef(m[1])
    if (ref) out.add(ref)
  }
  return [...out]
}

// url(/fonts/...) refs in a stylesheet.
function refsFromCss(css) {
  const out = new Set()
  const re = /url\(\s*['"]?(\/[^)'"]+)/g
  let m
  while ((m = re.exec(css))) {
    const ref = normalizeStaticRef(m[1])
    if (ref) out.add(ref)
  }
  return [...out]
}

// Root-absolute asset literals and relative dynamic imports in a script chunk.
function refsFromJs(js, filePath) {
  const out = new Set()
  const abs = /["'`](\/(?:assets|fonts|wallpapers|media)\/[^"'`\\\s]+)/g
  let m
  while ((m = abs.exec(js))) {
    const ref = normalizeStaticRef(m[1])
    if (ref) out.add(ref)
  }
  const rel = /import\(\s*["'](\.\/[^"']+)["']\s*\)/g
  while ((m = rel.exec(js))) {
    const joined = posix.normalize(posix.join(posix.dirname(filePath), m[1]))
    const ref = normalizeStaticRef('/' + joined.replace(/^\/+/, ''))
    if (ref) out.add(ref)
  }
  return [...out]
}

// Rewrites root-absolute asset paths to `base` (a webview resource URI).
function rewriteStaticPaths(text, base) {
  return text.replace(/(["'`])\/(assets|fonts|wallpapers|media)\//g, (all, quote, dir) => quote + base + '/' + dir + '/')
}

function rewriteCssRefs(css, base) {
  return css.replace(/url\(\s*(['"]?)\/(assets|fonts|wallpapers|media)\//g, (all, quote, dir) => 'url(' + quote + base + '/' + dir + '/')
}

// Rewrites the HTML entry to point at webview resource URLs.
function rewriteHtml(html, base) {
  return html.replace(/((?:src|href)=")\/(assets|fonts|wallpapers|media)\//g, (all, attr, dir) => attr + base + '/' + dir + '/')
}

function buildCsp(cspSource) {
  return [
    "default-src 'none'",
    `script-src 'unsafe-inline' ${cspSource}`,
    `style-src 'unsafe-inline' ${cspSource}`,
    // Ad images may be served from the runtime or from an ad CDN; a browser
    // loads either. connect-src stays closed, so no script traffic escapes.
    `img-src ${cspSource} data: blob: https:`,
    `font-src ${cspSource} data:`,
    `media-src ${cspSource} data: blob:`,
    "connect-src 'none'",
    `worker-src ${cspSource} blob:`,
    `frame-src ${cspSource} data: blob:`,
  ].join('; ')
}

function isSupportedVersion(version, supported) {
  return typeof version === 'string' && version.trim() === supported
}

// Selector input: healthy runtimes only, primary first, no duplicates.
function healthyRuntimes(probes, primary) {
  const seen = new Set()
  const out = []
  for (const probe of probes) {
    if (!probe || !probe.ok || seen.has(probe.url)) continue
    seen.add(probe.url)
    out.push(probe)
  }
  return out.sort((a, b) => (a.url === primary ? -1 : b.url === primary ? 1 : a.url.localeCompare(b.url)))
}

module.exports = {
  STATIC_ROOTS,
  isRootRelative,
  normalizeStaticRef,
  resolveRuntimeUrl,
  resolveHostTarget,
  refsFromHtml,
  refsFromCss,
  refsFromJs,
  rewriteStaticPaths,
  rewriteCssRefs,
  rewriteHtml,
  buildCsp,
  isSupportedVersion,
  healthyRuntimes,
}
