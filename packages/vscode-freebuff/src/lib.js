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
// `webviewOrigin` is the page's own origin inside the webview. The UI builds
// some URLs (the terminal socket) from the page's own host, so those are
// mapped back to the runtime only when they target the /api/ surface.
// Everything else off-runtime is still refused.
function resolveRuntimeUrl(raw, runtimeOrigin, webviewOrigin) {
  if (typeof raw !== 'string') throw new Error('refused non-string address')
  if (raw.charAt(0) === '/' && raw.charAt(1) !== '/') return raw
  var url
  try {
    url = new URL(raw, runtimeOrigin + '/')
  } catch (e) {
    throw new Error('bad address: ' + raw)
  }
  if (url.origin === runtimeOrigin) return url.pathname + url.search
  if (webviewOrigin) {
    // The terminal socket is built as ws(s)://<page host>/api/..., whose
    // origin is opaque ("null"), so compare hosts instead of origins.
    let webHost = null
    try {
      webHost = new URL(webviewOrigin).host
    } catch (e) {}
    if (webHost && url.host === webHost && url.pathname.indexOf('/api/') === 0) {
      return url.pathname + url.search
    }
  }
  throw new Error('refused non-runtime address: ' + url.origin)
}

// Host-side guard: every bridged request must land on the runtime its page
// was built for.
function resolveHostTarget(origin, raw) {
  const url = new URL(String(raw), origin + '/')
  if (url.origin !== origin) throw new Error('refused non-runtime address: ' + url.origin)
  return url.toString()
}

// Canonical origin of a runtime base URL.
function originOf(base) {
  try {
    return new URL(String(base)).origin
  } catch (e) {
    return String(base)
  }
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
  // Wallpaper thumbnails are derived at runtime with
  // `path.replace('/wallpapers/', '/wallpapers/thumbs/')`, so they never
  // appear as literals. Derive them statically for every wallpaper found.
  for (const ref of [...out]) {
    if (ref.indexOf('/wallpapers/') === 0 && ref.indexOf('/wallpapers/thumbs/') !== 0) {
      const thumb = normalizeStaticRef(ref.replace('/wallpapers/', '/wallpapers/thumbs/'))
      if (thumb) out.add(thumb)
    }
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

// Multi-engine runtimes listen on 127.0.0.1:4330 and up. The probed range
// comes from the `freebuff.enginePortRange` setting ("4330-4339"); nothing
// here reads registries or env files.
function parsePortRange(raw) {
  if (typeof raw !== 'string') return null
  const m = raw.trim().match(/^(\d{1,5})\s*-\s*(\d{1,5})$/)
  if (!m) return null
  const start = Number(m[1])
  const end = Number(m[2])
  if (start < 1 || end > 65535 || start > end || end - start > 99) return null
  return [start, end]
}

function engineUrls(start, end) {
  const out = []
  const s = Number(start)
  const e = Number(end)
  if (!Number.isInteger(s) || !Number.isInteger(e) || s < 1 || e > 65535 || s > e) return out
  for (let p = s; p <= e; p++) out.push('http://127.0.0.1:' + p)
  return out
}

// Cache location: the `freebuff.cacheDir` setting when set, else the host
// default (VS Code global storage). No host path is hardcoded here.
function resolveCacheDir(configured, fallback) {
  if (typeof configured === 'string' && configured.trim()) return configured.trim()
  return fallback
}

function escapeHtml(s) {
  return String(s).replace(/[&<>"']/g, (c) => {
    if (c === '&') return '&amp;'
    if (c === '<') return '&lt;'
    if (c === '>') return '&gt;'
    if (c === '"') return '&quot;'
    return '&#39;'
  })
}

// The bridge opens ad links in the user's browser. Only web schemes go out.
function isAllowedExternalUrl(raw) {
  let u
  try {
    u = new URL(String(raw))
  } catch (e) {
    return false
  }
  return u.protocol === 'http:' || u.protocol === 'https:' || u.protocol === 'mailto:'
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

// A chat tab on 0.0.188 carries only `{id, projectPath, spaceId}` (plus
// `openerId` when it was opened from another thread); `id` *is* the thread
// id. File tabs are spelled `file:<threadId>:<path>` and drafts carry
// `draft: true`. Older/synthetic shapes may also expose `threadId` or a
// `thread` object, so accept those too.
function tabThreadId(tab) {
  if (!tab || typeof tab !== 'object') return null
  if (tab.threadId) return tab.threadId
  if (tab.thread && typeof tab.thread === 'object' && tab.thread.id) return tab.thread.id
  const id = typeof tab.id === 'string' ? tab.id : ''
  if (!id || id.indexOf('file:') === 0) return null
  return id
}

function isFileTab(tab) {
  if (!tab || typeof tab !== 'object') return true
  if (tab.file) return true
  return typeof tab.id === 'string' && tab.id.indexOf('file:') === 0
}

// Side bar copy (slice 2b): pick the anchor chat tab from a Freebuff
// workspace bootstrap reply. A draft or file tab is never an anchor. A tab
// that was opened from another thread (`openerId`) is a child tab, so a
// root tab is preferred; a child still works when it is the only one.
function findAnchorTab(bootstrap) {
  const target = bootstrap && typeof bootstrap === 'object' && bootstrap.workspace && typeof bootstrap.workspace === 'object'
    ? bootstrap.workspace
    : bootstrap
  const tabs = target && Array.isArray(target.tabs) ? target.tabs : []
  const candidates = tabs.filter((t) => {
    if (!t || typeof t !== 'object') return false
    if (t.draft) return false
    if (isFileTab(t)) return false
    return !!tabThreadId(t)
  })
  return candidates.find((t) => !t.openerId) || candidates[0] || null
}

function anchorTabFromBootstrap(bootstrap) {
  return findAnchorTab(bootstrap)
}

// Rewrite a bootstrap reply so the side bar copy starts on a single file tab
// (no chat pane). Returns the rewritten object, or null when there is no
// anchor thread (caller should show a "start a chat in the tab" message).
function rewriteWorkspaceBootstrap(bootstrap) {
  const anchor = findAnchorTab(bootstrap)
  if (!anchor) return null
  const threadId = tabThreadId(anchor)
  const projectPath = anchor.projectPath || (anchor.thread && anchor.thread.projectPath)
  const spaceId = anchor.spaceId
  const pathVal = anchor.path || anchor.filePath || (anchor.file && anchor.file.path) || threadId
  const newTab = { id: 'file:' + threadId + ':' + pathVal, projectPath: projectPath, spaceId: spaceId, openerId: threadId, file: { threadId: threadId, path: pathVal } }
  const out = JSON.parse(JSON.stringify(bootstrap))
  const target = out && out.workspace && typeof out.workspace === 'object' ? out.workspace : out
  target.tabs = [newTab]
  target.activeId = newTab.id
  target.activeSpaceId = spaceId
  target.windows = []
  return out
}

// The anchor vanished between the host preflight and the page's own fetch.
// Serve a synthetic empty workspace instead of the unrewritten reply: the
// unrewritten reply would put a full chat pane (and its counted ads) in the
// side bar. Zero tabs means no chat pane; only the policy request fires.
function emptyWorkspaceBootstrap(bootstrap) {
  const out = JSON.parse(JSON.stringify(bootstrap || {}))
  const target = out && out.workspace && typeof out.workspace === 'object' ? out.workspace : out
  if (!target || typeof target !== 'object') return { workspace: { tabs: [], activeId: null, activeSpaceId: null, windows: [], spaces: [] } }
  target.tabs = []
  target.activeId = null
  target.activeSpaceId = null
  target.windows = []
  target.spaces = []
  return out
}

module.exports = {
  STATIC_ROOTS,
  isRootRelative,
  normalizeStaticRef,
  resolveRuntimeUrl,
  resolveHostTarget,
  originOf,
  refsFromHtml,
  refsFromCss,
  refsFromJs,
  rewriteStaticPaths,
  rewriteCssRefs,
  rewriteHtml,
  buildCsp,
  isSupportedVersion,
  healthyRuntimes,
  parsePortRange,
  engineUrls,
  resolveCacheDir,
  escapeHtml,
  isAllowedExternalUrl,
  findAnchorTab,
  anchorTabFromBootstrap,
  rewriteWorkspaceBootstrap,
  emptyWorkspaceBootstrap,
}
