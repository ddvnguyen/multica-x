'use strict'
const fs = require('fs')
const path = require('path')
const vscode = require('vscode')
const {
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
  rewriteWorkspaceBootstrap,
  emptyWorkspaceBootstrap,
} = require('./lib')

const SUPPORTED_VERSION = '0.0.188'
const CACHE_MARKER = 'mirror.json'

// Menu controls the side bar copy may press in the tab. Exact strings only:
// the side bar cannot ask the tab to click anything else.
const PRESS_SELECTORS = [
  '.sidebar-new-chat:not(.sidebar-projects-home)',
  '.sidebar-projects-home',
  '.sidebar-search-button',
  'button.shell-nav-button[aria-label="Home"]',
  'button.shell-nav-button[aria-label="Sites"]',
  'button.shell-nav-button[aria-label="Settings"]',
  'button.shell-nav-button[aria-label="Account"]',
]

// The side bar header shows Freebuff's own icon rail, so its destinations are
// read from the live DOM rather than listed here: this build (0.0.188) has
// Home, Sites, Settings, Join our Discord and Account, and a newer build may
// add more. A press therefore travels as a plain label, and only a label
// shaped like Freebuff's own (no quotes, brackets or escapes) may become a
// selector in the tab.
const NAV_LABEL_RE = /^[A-Za-z0-9][A-Za-z0-9 .,'&+/()_-]{0,39}$/
function navSelector(label) {
  if (typeof label !== 'string' || !NAV_LABEL_RE.test(label)) return null
  return 'button.shell-nav-button[aria-label="' + label + '"]'
}

// The side bar copy must never replace the user's open tabs, report
// presence, or create threads or projects. Everything else passes through
// untouched: rename, archive and pin live in the side bar (acceptance 4),
// and no ad call is ever filtered or rewritten. Exact paths only: a regex
// here once swallowed rename and archive.
const SIDEBAR_DENIED_POSTS = new Set([
  '/api/workspace',
  '/api/attention',
  '/api/threads',
  '/api/threads/',
  '/api/projects',
  '/api/projects/',
  '/api/cloud/projects',
  '/api/cloud/projects/',
  '/api/thread-scratch',
  '/api/thread-scratch/',
])

class UnsupportedVersion extends Error {}

let sidebarView = null
const sidebarWebviews = new Set()

// Test hook: mark a webview as the side bar copy without a full view Host.
function trackSidebarWebview(webview, on = true) {
  if (on) sidebarWebviews.add(webview)
  else sidebarWebviews.delete(webview)
}
let tabPanel = null
let pendingOpenThread = null
let pendingPress = null
let pendingNav = null
// Whether the tab's current page has announced it is listening. Clicks that
// arrive while the page is still loading are queued; clicks that arrive when
// it is ready go straight to the page and queue nothing, so a later reload
// can never replay them.
let tabPageReady = false
const sseClients = new Map()
const wsClients = new Map()
const httpCtls = new Map()

// Each page load is identified by a token injected into the page bridge.
// The host records the origin that page was built for, so a message that
// arrives after a runtime switch still goes to the old runtime, and a page
// the host did not build is refused. Only the most recent page may open new
// streams or sockets; an older page may still finish a one-shot write it
// posted from pagehide.
const pageStates = new WeakMap()
const MAX_PAGES_PER_WEBVIEW = 8

function newPageToken() {
  return Math.random().toString(36).slice(2) + Date.now().toString(36)
}

function beginPageTransition(webview) {
  const state = pageStates.get(webview)
  if (state) state.current = null
}

function beginPage(webview, token, origin) {
  let state = pageStates.get(webview)
  if (!state) {
    state = { current: null, pages: new Map() }
    pageStates.set(webview, state)
  }
  state.pages.set(token, origin)
  state.current = token
  if (state.pages.size > MAX_PAGES_PER_WEBVIEW) {
    for (const key of state.pages.keys()) {
      if (state.pages.size <= MAX_PAGES_PER_WEBVIEW) break
      if (key !== token) state.pages.delete(key)
    }
  }
}

function forgetPages(webview) {
  pageStates.delete(webview)
}

function pageFor(webview, token) {
  const state = pageStates.get(webview)
  if (!state || typeof token !== 'string' || !state.pages.has(token)) return null
  return { origin: state.pages.get(token), current: state.current === token }
}

function cfg() {
  return vscode.workspace.getConfiguration('freebuff')
}
function runtimeUrl() {
  return (cfg().get('runtimeUrl') || 'http://127.0.0.1:4320').replace(/\/+$/, '')
}
function extraRuntimeUrls() {
  const extra = cfg().get('extraRuntimeUrls')
  return Array.isArray(extra) ? extra.map((u) => String(u).trim().replace(/\/+$/, '')).filter(Boolean) : []
}
function enginePortRange() {
  const raw = cfg().get('enginePortRange')
  return parsePortRange(typeof raw === 'string' ? raw : '') || [4330, 4339]
}
function candidateRuntimes() {
  const set = new Set(['http://127.0.0.1:4320', runtimeUrl()])
  const [start, end] = enginePortRange()
  for (const u of engineUrls(start, end)) set.add(u)
  for (const u of extraRuntimeUrls()) set.add(u)
  return [...set]
}

async function probeRuntime(base) {
  let ok = false
  try {
    const r = await fetch(base + '/__freebuff/health', { signal: AbortSignal.timeout(3000) })
    const body = r.ok ? await r.json().catch(() => null) : null
    ok = !!(body && body.ok)
  } catch (e) {
    ok = false
  }
  return { url: base, ok, version: ok ? await readVersion(base) : null }
}
async function readVersion(base) {
  try {
    const r = await fetch(base + '/', { signal: AbortSignal.timeout(3000) })
    if (!r.ok) return null
    const html = await r.text()
    const m = html.match(/<title[^>]*>([^<]+)<\/title>/i)
    return m ? m[1].trim() : null
  } catch (e) {
    return null
  }
}

function storageDir(context) {
  const configured = cfg().get('cacheDir')
  const dir = resolveCacheDir(typeof configured === 'string' ? configured : '', path.join(context.globalStorageUri.fsPath, 'freebuff-ui'))
  fs.mkdirSync(dir, { recursive: true })
  return dir
}

function readMirror(dir) {
  try {
    return JSON.parse(fs.readFileSync(path.join(dir, CACHE_MARKER), 'utf8'))
  } catch (e) {
    return null
  }
}

// Copies every file the UI can reach from `/` out of the runtime once per
// version. Chunks are found through the relative `import("./x.js")` edges and
// fonts through the stylesheet's `url(/fonts/...)` refs, so on-demand chunks
// and fonts resolve locally afterwards.
async function mirrorUi(context, version, base) {
  const dir = storageDir(context)
  const mirror = readMirror(dir)
  if (mirror && mirror.version === version && mirror.base === base) return { dir, html: mirror.html }

  fs.rmSync(dir, { recursive: true, force: true })
  fs.mkdirSync(dir, { recursive: true })
  const entry = await fetch(base + '/')
  if (!entry.ok) throw new Error('runtime index answered ' + entry.status)
  const html = await entry.text()
  const queue = refsFromHtml(html)
  const seen = new Set()
  while (queue.length) {
    const batch = queue.splice(0, 8)
    await Promise.all(
      batch.map(async (ref) => {
        if (seen.has(ref)) return
        seen.add(ref)
        const res = await fetch(base + ref)
        if (!res.ok) {
          // Optional assets can 404 on a stripped runtime; the UI still runs.
          if (res.status !== 404) throw new Error(ref + ' answered ' + res.status)
          return
        }
        const buf = Buffer.from(await res.arrayBuffer())
        const dest = path.join(dir, ref.replace(/^\/+/, ''))
        fs.mkdirSync(path.dirname(dest), { recursive: true })
        fs.writeFileSync(dest, buf)
        if (ref.endsWith('.css')) for (const x of refsFromCss(buf.toString('utf8'))) queue.push(x)
        else if (ref.endsWith('.js')) for (const x of refsFromJs(buf.toString('utf8'), ref)) queue.push(x)
      }),
    )
  }
  fs.writeFileSync(path.join(dir, CACHE_MARKER), JSON.stringify({ version, base, html }))
  return { dir, html }
}

// The served copy points root-absolute asset paths at webview resource URLs.
// Binary files are hard-linked; only scripts and stylesheets are rewritten.
async function materialize(dir, html, base, rootUri) {
  const served = path.join(dir, 'serve')
  const stamp = path.join(served, CACHE_MARKER)
  try {
    if (JSON.parse(fs.readFileSync(stamp, 'utf8')).rootUri === rootUri) return served
  } catch (e) {
    /* rebuild */
  }
  fs.rmSync(served, { recursive: true, force: true })
  fs.mkdirSync(served, { recursive: true })
  const walk = (rel) => {
    const from = path.join(dir, rel)
    for (const entry of fs.readdirSync(from, { withFileTypes: true })) {
      const childRel = path.join(rel, entry.name)
      if (childRel.split(path.sep)[0] === 'serve' || childRel === CACHE_MARKER) continue
      const to = path.join(served, childRel)
      fs.mkdirSync(path.dirname(to), { recursive: true })
      if (entry.isDirectory()) walk(childRel)
      else if (entry.name.endsWith('.js')) fs.writeFileSync(to, rewriteStaticPaths(fs.readFileSync(path.join(dir, childRel), 'utf8'), rootUri))
      else if (entry.name.endsWith('.css')) fs.writeFileSync(to, rewriteCssRefs(fs.readFileSync(path.join(dir, childRel), 'utf8'), rootUri))
      else {
        try {
          fs.linkSync(path.join(dir, childRel), to)
        } catch (e) {
          fs.copyFileSync(path.join(dir, childRel), to)
        }
      }
    }
  }
  walk('.')
  fs.writeFileSync(stamp, JSON.stringify({ rootUri }))
  return served
}

function bridgeScript(origin, page) {
  return `(function () {
  var RUNTIME_ORIGIN = ${JSON.stringify(origin)};
  var resolveRuntimeUrl = ${resolveRuntimeUrl.toString()};
  // Unique per page load: after a reload or runtime switch, late messages
  // from the previous page can no longer match a pending id.
  var PAGE = ${JSON.stringify(page)};
  var pageLoc = window.location || {};
  var WEBVIEW_ORIGIN = pageLoc.origin || ((pageLoc.protocol || 'https:') + '//' + (pageLoc.host || ''));
  function toRuntimePath(url) {
    return resolveRuntimeUrl(url, RUNTIME_ORIGIN, WEBVIEW_ORIGIN);
  }
  var vscodeApi = null;
  function api() { if (!vscodeApi && window.acquireVsCodeApi) vscodeApi = window.acquireVsCodeApi(); return vscodeApi; }
  function post(m) { m.page = PAGE; var a = api(); if (a) a.postMessage(m); else setTimeout(function () { post(m); }, 50); }
  try { window.__fbPost = post; } catch (e) {}
  var seq = 0;
  var pendingFetch = {};
  var pendingWs = {};
  // Only these menu controls may be pressed by the host; the side bar copy
  // forwards its clicks here so the tab is the copy that navigates.
  var PRESS_OK = ${JSON.stringify(PRESS_SELECTORS)};
  var NAV_RE = new RegExp(${JSON.stringify(NAV_LABEL_RE.source)});
  // Press a control the app owns, retrying while it renders.
  function pressControl(selector) {
    (function press(tries) {
      var el = null;
      try { el = document.querySelector(selector) } catch (e) {}
      if (el) { try { el.click() } catch (e2) {} return }
      if (tries > 0) setTimeout(function () { press(tries - 1) }, 400);
    })(8);
  }
  function isBufferLike(v) {
    if (!v || typeof v.byteLength !== 'number') return false;
    if (v instanceof ArrayBuffer) return true;
    if (typeof ArrayBuffer !== 'undefined' && ArrayBuffer.isView(v)) return true;
    // Cross-realm ArrayBuffers fail instanceof; fall back to the brand check.
    try { return Object.prototype.toString.call(v) === '[object ArrayBuffer]'; }
    catch (e) { return false; }
  }
  function bytesToB64(src) {
    var b;
    if (src instanceof Uint8Array) b = src;
    else if (typeof ArrayBuffer !== 'undefined' && ArrayBuffer.isView(src)) b = new Uint8Array(src.buffer, src.byteOffset, src.byteLength);
    else b = new Uint8Array(src);
    var s = '';
    for (var i = 0; i < b.length; i++) s += String.fromCharCode(b[i]);
    return btoa(s);
  }
  function b64ToBytes(text) {
    var bin = atob(text);
    var b = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) b[i] = bin.charCodeAt(i);
    return b;
  }
  // A body that can be serialized without touching the event loop. On
  // pagehide/beforeunload the UI posts its exit engagement through fetch and
  // expects the request to be on its way before the page is gone, so these
  // are handed to the host synchronously.
  function syncBody(bodyInit) {
    if (bodyInit == null) return { ser: null };
    if (typeof bodyInit === 'string') return { ser: { text: bodyInit } };
    if (typeof URLSearchParams !== 'undefined' && bodyInit instanceof URLSearchParams) {
      return { ser: { text: bodyInit.toString(), contentType: 'application/x-www-form-urlencoded;charset=UTF-8' } };
    }
    if (isBufferLike(bodyInit)) return { ser: { b64: bytesToB64(bodyInit) } };
    return null;
  }
  // Serialize any other BodyInit the way a browser would send it, so FormData
  // uploads (multipart boundary included) arrive intact.
  function serializeBody(bodyInit, method) {
    try {
      var req = new Request('https://bridge.invalid/', { method: (method && method !== 'GET' && method !== 'HEAD') ? method : 'POST', body: bodyInit, duplex: 'half' });
      return req.arrayBuffer().then(function (buf) {
        return { b64: bytesToB64(buf), contentType: req.headers.get('content-type') };
      });
    } catch (e) {
      try {
        var req2 = new Request('https://bridge.invalid/', { method: (method && method !== 'GET' && method !== 'HEAD') ? method : 'POST', body: bodyInit });
        return req2.arrayBuffer().then(function (buf) {
          return { b64: bytesToB64(buf), contentType: req2.headers.get('content-type') };
        });
      } catch (e2) { return Promise.reject(e2); }
    }
  }
  function headersHaveContentType(headers) {
    if (!headers) return false;
    if (typeof headers.has === 'function') { try { return headers.has('content-type'); } catch (e) { return false; } }
    for (var k in headers) { if (Object.prototype.hasOwnProperty.call(headers, k) && String(k).toLowerCase() === 'content-type') return true; }
    return false;
  }
  function sendFetch(id, url, method, headers, ser, signal, keepalive) {
    var bodyText = ser && ser.text != null ? ser.text : null;
    var bodyB64 = ser && ser.b64 ? ser.b64 : null;
    var outHeaders = headers;
    if (ser && ser.contentType && !headersHaveContentType(headers)) {
      outHeaders = {};
      for (var k in headers) { if (Object.prototype.hasOwnProperty.call(headers, k)) outHeaders[k] = headers[k]; }
      outHeaders['content-type'] = ser.contentType;
    }
    return new Promise(function (resolve, reject) {
      var controllerRef = { current: null };
      var stream = null;
      try { stream = new ReadableStream({ start: function (c) { controllerRef.current = c; } }); } catch (e) { stream = null; }
      var entry = { resolve: resolve, reject: reject, controllerRef: controllerRef, stream: stream, chunks: [], status: 0, statusText: '', headers: {}, url: url, responded: false };
      pendingFetch[id] = entry;
      var target;
      try { target = toRuntimePath(url); } catch (e) { delete pendingFetch[id]; reject(e); return; }
      if (signal) {
        if (signal.aborted) { delete pendingFetch[id]; reject(signal.reason || new Error('aborted')); return; }
        try { signal.addEventListener('abort', function () { post({ type: 'fb-http-abort', id: id }); }); } catch (e) {}
      }
      post({ type: 'fb-http', id: id, url: target, method: method, headers: outHeaders, body: bodyText, bodyB64: bodyB64, keepalive: keepalive });
      setTimeout(function () { var p = pendingFetch[id]; if (p) { delete pendingFetch[id]; if (p.responded && p.controllerRef.current) { try { p.controllerRef.current.error(new Error('bridge timeout ' + url)); } catch (e) {} } else p.reject(new Error('bridge timeout ' + url)); } }, 120000);
    });
  }
  window.fetch = function (input, init) {
    var url = typeof input === 'string' ? input : (input && input.url);
    if (typeof URL !== 'undefined' && input instanceof URL) url = input.toString();
    var method = (init && init.method) || (input && input.method) || 'GET';
    var headers = (init && init.headers) || ((input && input.headers) || {});
    if (headers && typeof headers.forEach === 'function') { var flat = {}; try { headers.forEach(function (v, k) { flat[k] = v; }); } catch (e) {} headers = flat; }
    var bodyInit = (init && init.body !== undefined) ? init.body : (input && input.body);
    var signal = (init && init.signal) || (input && input.signal) || null;
    var keepalive = !!(init && init.keepalive);
    var id = PAGE + '-f' + (++seq);
    var quick = syncBody(bodyInit);
    if (quick) return sendFetch(id, url, method, headers, quick.ser, signal, keepalive);
    return serializeBody(bodyInit, method).then(function (ser) {
      return sendFetch(id, url, method, headers, ser, signal, keepalive);
    });
  };
  function BridgeEventSource(url) {
    var id = PAGE + '-e' + (++seq);
    var self = this;
    this.url = String(url); this.readyState = 0; this.onmessage = null; this.onopen = null; this.onerror = null; this._listeners = {};
    this.addEventListener = function (t, fn) { (self._listeners[t] = self._listeners[t] || []).push(fn); };
    this.removeEventListener = function (t, fn) { self._listeners[t] = (self._listeners[t] || []).filter(function (f) { return f !== fn; }); };
    this.close = function () { self.readyState = 2; post({ type: 'fb-sse-close', id: id }); };
    pendingWs[id] = this;
    var target;
    try { target = toRuntimePath(String(url)); } catch (e) { setTimeout(function () { if (self.onerror) self.onerror({}); }, 0); return; }
    post({ type: 'fb-sse-open', id: id, url: target });
  }
  window.EventSource = BridgeEventSource;
  function BridgeSocket(url, protocols) {
    var id = PAGE + '-w' + (++seq);
    var self = this;
    this.url = String(url); this.readyState = BridgeSocket.CONNECTING; this.protocol = ''; this.onmessage = null; this.onopen = null; this.onerror = null; this.onclose = null; this._listeners = {};
    this.binaryType = 'arraybuffer';
    this.addEventListener = function (t, fn) { (self._listeners[t] = self._listeners[t] || []).push(fn); };
    this.removeEventListener = function (t, fn) { self._listeners[t] = (self._listeners[t] || []).filter(function (f) { return f !== fn; }); };
    this.send = function (d) {
      if (typeof d === 'string') post({ type: 'fb-ws-send', id: id, data: d, binary: false });
      else if (d instanceof ArrayBuffer || ArrayBuffer.isView(d)) post({ type: 'fb-ws-send', id: id, data: bytesToB64(d), binary: true });
    };
    this.close = function () { self.readyState = BridgeSocket.CLOSING; post({ type: 'fb-ws-close', id: id }); };
    pendingWs[id] = this;
    var target;
    try { target = toRuntimePath(String(url)); } catch (e) { setTimeout(function () { if (self.onerror) self.onerror({}); }, 0); return; }
    post({ type: 'fb-ws-open', id: id, url: target });
  }
  BridgeSocket.CONNECTING = 0;
  BridgeSocket.OPEN = 1;
  BridgeSocket.CLOSING = 2;
  BridgeSocket.CLOSED = 3;
  BridgeSocket.prototype.CONNECTING = 0;
  BridgeSocket.prototype.OPEN = 1;
  BridgeSocket.prototype.CLOSING = 2;
  BridgeSocket.prototype.CLOSED = 3;
  window.WebSocket = BridgeSocket;
  window.open = function (u) { post({ type: 'fb-open-external', url: String(u) }); return null; };
  // Images the app points at the runtime (avatars, ad creatives) are fetched
  // through the bridge and handed to the page as blob URLs. React sets src
  // with setAttribute, so both paths are covered.
  function bridgeImageSrc(el, value) {
    window.fetch(value).then(function (res) {
      if (!res.ok) return null;
      return res.blob().then(function (blob) { setSrcDirect(el, URL.createObjectURL(blob)); });
    }).catch(function () {});
  }
  function setSrcDirect(el, value) {
    try {
      if (typeof setSrcDirect.orig === 'function') setSrcDirect.orig.call(el, value);
      else setSrcDirect.orig.set.call(el, value);
    } catch (e) {
      try { el.setAttribute('src', value); } catch (e2) {}
    }
  }
  var imgSrcDesc = Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, 'src');
  if (imgSrcDesc && imgSrcDesc.set) {
    setSrcDirect.orig = imgSrcDesc.set;
    Object.defineProperty(HTMLImageElement.prototype, 'src', {
      configurable: true,
      get: function () { return imgSrcDesc.get.call(this); },
      set: function (value) {
        var target = typeof value === 'string' && value.charAt(0) === '/' && value.charAt(1) !== '/';
        if (!target) { imgSrcDesc.set.call(this, value); return; }
        bridgeImageSrc(this, value);
      },
    });
  } else {
    setSrcDirect.orig = null;
  }
  var origSetAttribute = HTMLImageElement.prototype.setAttribute;
  HTMLImageElement.prototype.setAttribute = function (name, value) {
    if (String(name).toLowerCase() === 'src' && typeof value === 'string' && value.charAt(0) === '/' && value.charAt(1) !== '/') {
      bridgeImageSrc(this, value);
      return;
    }
    return origSetAttribute.call(this, name, value);
  };
  function dispatch(obj, type, ev) {
    try { if (type === 'message' && obj.onmessage) obj.onmessage(ev); } catch (e) {}
    try { if (type === 'open' && obj.onopen) obj.onopen(ev); } catch (e) {}
    try { if (type === 'error' && obj.onerror) obj.onerror(ev); } catch (e) {}
    try { if (type === 'close' && obj.onclose) obj.onclose(ev); } catch (e) {}
    (obj._listeners[type] || []).forEach(function (fn) { try { fn(ev); } catch (e) {} });
  }
  function nullBodyStatus(status) { return status === 204 || status === 205 || status === 304; }
  window.addEventListener('message', function (e) {
    var m = e.data;
    if (!m || !m.type) return;
    if (m.type === 'fb-http-result') {
      var p = pendingFetch[m.id];
      if (!p) return;
      p.status = m.status;
      p.statusText = m.statusText || '';
      p.headers = m.headers || {};
      p.responded = true;
      if (!p.stream) return;
      try {
        var resp = nullBodyStatus(m.status)
          ? new Response(null, { status: m.status, statusText: p.statusText, headers: p.headers })
          : new Response(p.stream, { status: m.status, statusText: p.statusText, headers: p.headers });
        try { Object.defineProperty(resp, 'url', { value: p.url }); } catch (e2) {}
        p.resolve(resp);
      } catch (e3) { delete pendingFetch[m.id]; p.reject(e3); }
      return;
    }
    if (m.type === 'fb-http-chunk') {
      var pc = pendingFetch[m.id];
      if (!pc) return;
      var bytes = m.chunkB64 ? b64ToBytes(m.chunkB64) : new Uint8Array(0);
      if (pc.controllerRef.current) { try { pc.controllerRef.current.enqueue(bytes); } catch (e4) {} }
      else pc.chunks.push(bytes);
      return;
    }
    if (m.type === 'fb-http-done') {
      var pd = pendingFetch[m.id];
      if (!pd) return;
      delete pendingFetch[m.id];
      if (pd.controllerRef.current) { try { pd.controllerRef.current.close(); } catch (e5) {} return; }
      if (!pd.stream) {
        var total = 0, i;
        for (i = 0; i < pd.chunks.length; i++) total += pd.chunks[i].length;
        var all = new Uint8Array(total), off = 0;
        for (i = 0; i < pd.chunks.length; i++) { all.set(pd.chunks[i], off); off += pd.chunks[i].length; }
        try {
          var r2 = nullBodyStatus(pd.status)
            ? new Response(null, { status: pd.status, statusText: pd.statusText, headers: pd.headers })
            : new Response(all, { status: pd.status, statusText: pd.statusText, headers: pd.headers });
          try { Object.defineProperty(r2, 'url', { value: pd.url }); } catch (e6) {}
          pd.resolve(r2);
        } catch (e7) { pd.reject(e7); }
      }
      return;
    }
    if (m.type === 'fb-http-error') {
      var q = pendingFetch[m.id];
      if (!q) return;
      delete pendingFetch[m.id];
      var err = new Error(m.message || 'bridge error');
      if (q.responded && q.controllerRef.current) { try { q.controllerRef.current.error(err); } catch (e8) {} }
      else q.reject(err);
      return;
    }
    if (m.type === 'fb-ev-open') { var s = pendingWs[m.id]; if (s) { s.readyState = 1; dispatch(s, 'open', {}); } return; }
    if (m.type === 'fb-ev-message') { var s2 = pendingWs[m.id]; if (s2) { var data = m.binary ? b64ToBytes(m.data).buffer : m.data; dispatch(s2, m.event || 'message', { data: data, type: m.event || 'message' }); } return; }
    if (m.type === 'fb-ev-error') { var s3 = pendingWs[m.id]; if (s3) dispatch(s3, 'error', {}); return; }
    if (m.type === 'fb-ev-close') { var s4 = pendingWs[m.id]; if (s4) { s4.readyState = 3; dispatch(s4, 'error', {}); dispatch(s4, 'close', {}); delete pendingWs[m.id]; } return; }
    if (m.type === 'fb-open-thread') {
      var openPayload = { threadId: m.threadId, projectPath: m.projectPath };
      try {
        var cb = window.__fbOpenThread;
        if (typeof cb === 'function') { cb(openPayload); post({ type: 'fb-open-thread-done', threadId: m.threadId }) }
        else window.__fbPendingOpen = openPayload;
      } catch (e) {}
      return;
    }
    if (m.type === 'fb-press') {
      if (PRESS_OK.indexOf(m.selector) === -1) return;
      pressControl(m.selector);
      return;
    }
    if (m.type === 'fb-nav') {
      // A rail destination, by the label the side bar read from the rail.
      if (typeof m.label !== 'string' || !NAV_RE.test(m.label)) return;
      pressControl('button.shell-nav-button[aria-label="' + m.label + '"]');
      return;
    }
  });
  // Tell the host the bridge is listening: it may have a thread click that
  // arrived before this page existed.
  setTimeout(function () { post({ type: 'fb-page-ready' }) }, 0);
})();`
}

async function buildHtml(context, webview, page, base, opts) {
  opts = opts || {}
  const origin = originOf(base)
  const version = await readVersion(base)
  if (version === null) throw new Error('runtime did not answer on ' + base)
  if (!isSupportedVersion(version, SUPPORTED_VERSION)) throw new UnsupportedVersion(version)
  const mirrored = await mirrorUi(context, version, base)
  const served = path.join(mirrored.dir, 'serve')
  const rootUri = webview.asWebviewUri(vscode.Uri.file(served)).toString().replace(/\/+$/, '')
  await materialize(mirrored.dir, mirrored.html, base, rootUri)
  let out = rewriteHtml(mirrored.html, rootUri)
  const csp = buildCsp(webview.cspSource)
  if (opts.earlyScript) {
    out = out.replace('</head>', `<script>${opts.earlyScript}</` + `script>\n</head>`)
  }
  out = out.replace('</head>', `<meta http-equiv="Content-Security-Policy" content="${csp}">\n</head>`)
  const boot = `<script>${bridgeScript(origin, page)}</` + `script>`
  out = out.includes('</body>') ? out.replace('</body>', `${boot}\n</body>`) : out + boot
  webview.options = { enableScripts: true, localResourceRoots: [vscode.Uri.file(served)] }
  return out
}

function errorPage(message) {
  return `<body style="font:13px var(--vscode-font-family);padding:16px;color:var(--vscode-foreground)">${message}</body>`
}

const CHUNK_BYTES = 65536

// A disposed webview rejects every postMessage. Host work the page started
// just before closing (an exit beacon, an upload) still finishes, so its
// replies must be dropped quietly instead of surfacing as unhandled
// rejections in the extension host log.
function postTo(webview, message) {
  if (!webview) return
  try {
    const sent = webview.postMessage(message)
    if (sent && typeof sent.then === 'function') sent.then(undefined, () => {})
  } catch (e) {
    /* the panel is gone */
  }
}

function streamHttp(webview, m, origin) {
  const isSidebarBootstrap = sidebarWebviews.has(webview) && /\/api\/workspace\/bootstrap(\?|$)/.test(String(m.url || ''))
  let target
  try {
    target = resolveHostTarget(origin, m.url)
  } catch (e) {
    postTo(webview, { type: 'fb-http-error', id: m.id, message: String(e.message) })
    return
  }
  if (isSidebarBootstrap) {
    const hh = {}
    if (m.headers && typeof m.headers === 'object') {
      for (const [k, v] of Object.entries(m.headers)) {
        const l = k.toLowerCase()
        if (l === 'host' || l === 'origin' || l === 'referer' || l === 'content-length' || l === 'accept-encoding') continue
        hh[l] = v
      }
    }
    const u = new URL(target)
    hh.host = u.host
    hh.origin = origin
    fetch(target, { method: 'GET', headers: hh })
      .then(async (r) => {
        const rh = {}
        r.headers.forEach((v, k) => { rh[k.toLowerCase()] = v })
        let body = await r.text()
        try {
          const j = JSON.parse(body)
          const rw = rewriteWorkspaceBootstrap(j)
          // Never serve the unrewritten reply to the menu copy: the anchor
          // may have vanished between the host preflight and this fetch, and
          // the full reply carries a chat pane with counted ads.
          body = JSON.stringify(rw || emptyWorkspaceBootstrap(j))
        } catch (e) {}
        postTo(webview, { type: 'fb-http-result', id: m.id, status: r.status, statusText: r.statusText, headers: rh })
        const buf = Buffer.from(body, 'utf8')
        for (let off = 0; off < buf.length; off += CHUNK_BYTES) {
          postTo(webview, { type: 'fb-http-chunk', id: m.id, chunkB64: buf.subarray(off, off + CHUNK_BYTES).toString('base64') })
        }
        postTo(webview, { type: 'fb-http-done', id: m.id })
      })
      .catch((e) => {
        postTo(webview, { type: 'fb-http-error', id: m.id, message: String((e && e.message) || e) })
      })
    return
  }
  const hh = {}
  if (m.headers && typeof m.headers === 'object') {
    for (const [k, v] of Object.entries(m.headers)) {
      const l = k.toLowerCase()
      if (l === 'host' || l === 'origin' || l === 'referer' || l === 'content-length' || l === 'accept-encoding') continue
      hh[l] = v
    }
  }
  const u = new URL(target)
  hh.host = u.host
  hh.origin = origin
  const ctl = new AbortController()
  const method = m.method || 'GET'
  // The method decides what a tab close may abort: one-shot writes still
  // have to reach the runtime.
  httpCtls.set(m.id, { ctl, webview, method })
  let bodyBuf
  if (m.bodyB64) bodyBuf = Buffer.from(m.bodyB64, 'base64')
  else if (method !== 'GET' && method !== 'HEAD' && m.body != null) bodyBuf = m.body
  fetch(target, {
    method,
    headers: hh,
    body: method !== 'GET' && method !== 'HEAD' ? bodyBuf : undefined,
    signal: ctl.signal,
  })
    .then(async (r) => {
      const rh = {}
      r.headers.forEach((v, k) => {
        rh[k.toLowerCase()] = v
      })
      postTo(webview, { type: 'fb-http-result', id: m.id, status: r.status, statusText: r.statusText, headers: rh })
      if (!r.body) {
        postTo(webview, { type: 'fb-http-done', id: m.id })
        return
      }
      const reader = r.body.getReader()
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        for (let off = 0; off < value.length; off += CHUNK_BYTES) {
          postTo(webview, { type: 'fb-http-chunk', id: m.id, chunkB64: Buffer.from(value.subarray(off, off + CHUNK_BYTES)).toString('base64') })
        }
      }
      postTo(webview, { type: 'fb-http-done', id: m.id })
    })
    .catch((e) => {
      if (String((e && e.name) || '') === 'AbortError') return
      postTo(webview, { type: 'fb-http-error', id: m.id, message: String((e && e.message) || e) })
    })
    .finally(() => {
      httpCtls.delete(m.id)
    })
}

// Every bridged connection is tagged with its webview so a tab close,
// reload or runtime switch cannot leak the old runtime's stream into the
// new page.
function closeWebviewConnections(webview) {
  for (const [id, c] of httpCtls) {
    if (!webview || c.webview === webview) {
      httpCtls.delete(id)
      // The page sends its exit engagement from pagehide as a POST that is
      // already on its way here. Abort response streams only; a one-shot
      // write finishes on the host even though the page is gone.
      if (c.method === 'GET' || c.method === 'HEAD') {
        try {
          c.ctl.abort()
        } catch (e) {}
      }
    }
  }
  for (const [id, c] of sseClients) {
    if (!webview || c.webview === webview) {
      try {
        c.ctl.abort()
      } catch (e) {}
      sseClients.delete(id)
    }
  }
  for (const [id, c] of wsClients) {
    if (!webview || c.webview === webview) {
      try {
        c.ws.close()
      } catch (e) {}
      wsClients.delete(id)
    }
  }
}

function handleBridgeMessage(webview, m) {
  if (!m || !m.type) return
  // Resolve the message against the runtime its page was built for, never
  // the runtime selected now: a switch must not redirect the old page's
  // exit engagement to the new runtime, and a webview the host did not
  // build has no runtime at all.
  const page = pageFor(webview, m.page)
  if (!page) return
  const { origin, current } = page
  // A page that just told the host it is listening gets a thread click that
  // arrived while it was still loading. Deliver once: anything replayed on
  // a later reload would reopen a stale thread or re-press a stale control.
  if (m.type === 'fb-page-ready') {
    if (tabPanel && webview === tabPanel.webview) {
      tabPageReady = true
      const open = pendingOpenThread
      pendingOpenThread = null
      if (open) postTo(webview, { type: 'fb-open-thread', threadId: open.threadId, projectPath: open.projectPath })
      const press = pendingPress
      pendingPress = null
      if (press) postTo(webview, { type: 'fb-press', selector: press })
      const nav = pendingNav
      pendingNav = null
      if (nav) postTo(webview, { type: 'fb-nav', label: nav })
    }
    return
  }
  if (m.type === 'fb-open-thread-done') {
    if (tabPanel && webview === tabPanel.webview) pendingOpenThread = null
    return
  }
  if (sidebarWebviews.has(webview) && m.type === 'fb-http') {
    const method = String(m.method || 'GET').toUpperCase()
    // Compare on the resolved pathname, i.e. what will actually be sent: a
    // raw absolute or //-relative URL must not skip the list. Unresolvable
    // URLs fail closed (streamHttp would refuse them too).
    let urlPath = null
    try {
      urlPath = new URL(resolveHostTarget(origin, m.url)).pathname
    } catch (e) {}
    if (method === 'POST' && (urlPath === null || SIDEBAR_DENIED_POSTS.has(urlPath))) {
      postTo(webview, { type: 'fb-http-result', id: m.id, status: 204, statusText: '', headers: {} })
      postTo(webview, { type: 'fb-http-done', id: m.id })
      return
    }
  }
  if (m.type === 'fb-http') {
    const method = String(m.method || 'GET').toUpperCase()
    // A superseded page may only finish a one-shot write (its pagehide
    // beacon); it may not open a new response stream.
    if (!current && (method === 'GET' || method === 'HEAD')) return
    streamHttp(webview, m, origin)
    return
  }
  // A superseded page may not open new streams or sockets, nor send on the
  // old ones.
  if (!current) return
  if (m.type === 'fb-http-abort') {
    const c = httpCtls.get(m.id)
    if (c) {
      try {
        c.ctl.abort()
      } catch (e) {}
      httpCtls.delete(m.id)
    }
    return
  }
  if (m.type === 'fb-sse-open') {
    let target
    try {
      target = resolveHostTarget(origin, m.url)
    } catch (e) {
      postTo(webview, { type: 'fb-ev-error', id: m.id })
      return
    }
    const ctl = new AbortController()
    sseClients.set(m.id, { webview, ctl })
    const u = new URL(target)
    fetch(target, { headers: { host: u.host, origin: origin, accept: 'text/event-stream' }, signal: ctl.signal })
      .then(async (r) => {
        if (!r.ok || !r.body) {
          postTo(webview, { type: 'fb-ev-error', id: m.id })
          return
        }
        postTo(webview, { type: 'fb-ev-open', id: m.id })
        const reader = r.body.getReader()
        const dec = new TextDecoder()
        let buf = ''
        for (;;) {
          const { done, value } = await reader.read()
          if (done) break
          buf += dec.decode(value, { stream: true })
          let idx
          while ((idx = buf.indexOf('\n\n')) !== -1) {
            const chunk = buf.slice(0, idx)
            buf = buf.slice(idx + 2)
            let event = 'message'
            const data = []
            for (const line of chunk.split('\n')) {
              if (line.startsWith('event:')) event = line.slice(6).trim()
              else if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''))
            }
            if (data.length) postTo(webview, { type: 'fb-ev-message', id: m.id, data: data.join('\n'), event, binary: false })
          }
        }
        postTo(webview, { type: 'fb-ev-close', id: m.id })
      })
      .catch(() => {
        postTo(webview, { type: 'fb-ev-error', id: m.id })
      })
    return
  }
  if (m.type === 'fb-sse-close') {
    const c = sseClients.get(m.id)
    if (c) {
      try {
        c.ctl.abort()
      } catch (e) {}
      sseClients.delete(m.id)
    }
    return
  }
  if (m.type === 'fb-ws-open') {
    let Ws
    try {
      Ws = require('ws')
    } catch (e) {
      postTo(webview, { type: 'fb-ev-error', id: m.id })
      return
    }
    let target
    try {
      target = resolveHostTarget(origin, m.url).replace(/^http/, 'ws')
    } catch (e) {
      postTo(webview, { type: 'fb-ev-error', id: m.id })
      return
    }
    const u = new URL(target)
    try {
      const ws = new Ws(target, { headers: { host: u.host, origin: origin } })
      wsClients.set(m.id, { webview, ws })
      ws.on('open', () => postTo(webview, { type: 'fb-ev-open', id: m.id }))
      // ws 8 delivers text frames as Buffer; the isBinary flag tells them apart.
      ws.on('message', (data, isBinary) => {
        if (isBinary === false || typeof data === 'string') {
          postTo(webview, { type: 'fb-ev-message', id: m.id, data: typeof data === 'string' ? data : Buffer.from(data).toString('utf8'), binary: false })
        } else {
          postTo(webview, { type: 'fb-ev-message', id: m.id, data: Buffer.from(data).toString('base64'), binary: true })
        }
      })
      ws.on('error', () => postTo(webview, { type: 'fb-ev-error', id: m.id }))
      ws.on('close', () => {
        postTo(webview, { type: 'fb-ev-close', id: m.id })
        wsClients.delete(m.id)
      })
    } catch (e) {
      postTo(webview, { type: 'fb-ev-error', id: m.id })
    }
    return
  }
  if (m.type === 'fb-ws-send') {
    const c = wsClients.get(m.id)
    if (c) {
      try {
        c.ws.send(m.binary ? Buffer.from(m.data, 'base64') : m.data)
      } catch (e) {}
    }
    return
  }
  if (m.type === 'fb-ws-close') {
    const c = wsClients.get(m.id)
    if (c) {
      try {
        c.ws.close()
      } catch (e) {}
      wsClients.delete(m.id)
    }
    return
  }
  if (m.type === 'fb-open-external') {
    if (m.url && isAllowedExternalUrl(m.url)) {
      try {
        vscode.env.openExternal(vscode.Uri.parse(String(m.url)))
      } catch (e) {}
    }
  }
}

async function loadTab(context) {
  const panel = ensureTab(context)
  const webview = panel.webview
  // Drop the previous page's streams first: ids are unique per page load,
  // but the old runtime's socket must not keep feeding the new page. The
  // records stay: the old page may still deliver a one-shot write.
  closeWebviewConnections(webview)
  beginPageTransition(webview)
  // A new page is loading: it has not announced readiness, so clicks queue
  // instead of posting into the old (or no) page.
  tabPageReady = false
  const base = runtimeUrl()
  const origin = originOf(base)
  const page = newPageToken()
  // VS Code ignores an html assignment that does not change the value, so a
  // reload of an unchanged page (or of an identical error page) would be a
  // no-op. The marker comment is inert and only makes the document new.
  const setPage = (html) => {
    if (tabPanel === panel) webview.html = html + `\n<!-- freebuff:${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)} -->`
  }
  try {
    const html = await buildHtml(context, webview, page, base, { earlyScript: DESKTOP_SHIM })
    if (tabPanel !== panel) return
    // Register before assigning the document: the page may post its first
    // request immediately.
    beginPage(webview, page, origin)
    let out = html
    if (out.includes('</head>')) out = out.replace('</head>', TAB_CSS + '\n</head>')
    else out = TAB_CSS + out
    if (out.includes('</body>')) out = out.replace('</body>', TAB_SCRIPT + '\n</body>')
    else out = out + TAB_SCRIPT
    setPage(out)
  } catch (e) {
    if (tabPanel !== panel) return
    if (e instanceof UnsupportedVersion) {
      setPage(errorPage(`Unsupported Freebuff version: ${e.message}. This extension supports ${SUPPORTED_VERSION}.`))
    } else {
      setPage(errorPage(`Freebuff runtime unreachable: ${String((e && e.message) || e)}`))
    }
  }
}

function ensureTab(context) {
  if (tabPanel) {
    tabPanel.reveal(vscode.ViewColumn.One, false)
    return tabPanel
  }
  const panel = vscode.window.createWebviewPanel('freebuff.tab', 'Freebuff', vscode.ViewColumn.One, {
    enableScripts: true,
    retainContextWhenHidden: true,
  })
  // Capture the webview: `panel.webview` throws "Webview is disposed" once
  // the panel is gone, and dispose is exactly when this webview is needed.
  const webview = panel.webview
  tabPanel = panel
  panel.onDidDispose(() => {
    closeWebviewConnections(webview)
    forgetPages(webview)
    // The tab is gone: a queued thread or press must not fire into
    // whatever tab opens next, and nothing may post into the dead page.
    pendingOpenThread = null
    pendingPress = null
    pendingNav = null
    tabPageReady = false
    if (tabPanel === panel) tabPanel = null
  })
  webview.onDidReceiveMessage((m) => {
    if (m && typeof m.type === 'string' && m.type.startsWith('fb-')) handleBridgeMessage(webview, m)
  })
  return panel
}

function openTab(context) {
  ensureTab(context)
  loadTab(context)
}

// The Owner lifted the plan's "the tab gets no CSS" rule for layout only
// (2026-12-09): Freebuff's frame leaves an 8 px gap on the right and bottom
// plus rounded corners, so its content sat inset in the webview. This removes
// only that chrome. Nothing here hides, collapses or resizes an ad, and no ad
// call is filtered: the tab still shows the same ad placements as a browser.
//
// The icon rail is the one thing hidden: the side bar copy shows the same rail
// as its header, so in the tab it is a pure duplicate of the menu that lives
// in the VS Code side bar (Owner, 2026-12-09). It carries navigation only.
const TAB_CSS = `<style>
  /* VS Code gives a webview body a 20px padding; Freebuff expects the whole
     window, so the app sat inset by 20px on both sides. */
  html, body, #root { height: 100% !important; margin: 0 !important; padding: 0 !important; }
  .workspace-frame {
    margin-left: 0 !important;
    margin-right: 0 !important;
    margin-bottom: 0 !important;
    border-radius: 0 !important;
  }
  .workspace-frame-content { border-radius: 0 !important; }
  .workspace-frame-edge { display: none !important; }
  /* The same rail is the side bar copy's header; do not show it twice. */
  .shell-navigation { display: none !important; }
</style>`

// The tab keeps Freebuff's page content and gives up its own left menu: the
// VS Code side bar already shows that menu. Press Freebuff's own collapse
// button instead of hiding the menu with CSS - a hidden but mounted menu keeps
// requesting its sidebar ad and reports it as viewed (measured on this card).
// Stop after the first collapse so a person who reopens the menu is not
// fought, and retry because the button only exists after the app renders.
const TAB_SCRIPT = `<script>
(function () {
  function isCollapsed(aside) {
    return aside.getAttribute('data-collapsed') === 'true' || aside.hasAttribute('inert');
  }
  function collapse() {
    var aside = document.querySelector('.project-sidebar');
    if (!aside) return false;
    if (isCollapsed(aside)) return true;
    var btn = document.querySelector('.shell-sidebar-toggle[aria-label="Collapse left sidebar"]');
    if (btn) try { btn.click(); } catch (e) {}
    return isCollapsed(aside);
  }
  var tries = 0;
  var timer = setInterval(function () {
    tries += 1;
    if (collapse() || tries > 40) clearInterval(timer);
  }, 500);
  window.addEventListener('load', collapse);
})();
</script>`

const DESKTOP_SHIM = "window.freebuffDesktop = window.freebuffDesktop || { onMenuCommand: function(){ return function(){}; }, onOpenNeedsYou: function(cb){ window.__fbOpenThread = cb; try { if (window.__fbPendingOpen) { var p = window.__fbPendingOpen; window.__fbPendingOpen = null; setTimeout(function(){ cb(p) }, 0) } } catch (e) {} return function(){}; } };"

const SIDEBAR_SCRIPT = `<script>
(function () {
  function post(m) { try { if (window.__fbPost) window.__fbPost(m); } catch (e) {} }
  function handleThreadClick(e) {
    var sel = e && e.target && e.target.closest ? e.target.closest('.sidebar-thread-select') : null;
    if (!sel) return;
    // Route the click; do not let the menu copy open the chat itself (that
    // would replace its own tabs and pull ad calls into the side bar).
    e.preventDefault();
    e.stopPropagation();
    if (e.stopImmediatePropagation) e.stopImmediatePropagation();
    var row = sel.closest('.sidebar-thread');
    var key = row ? Object.keys(row).find(function (k) { return k.indexOf('__reactFiber') === 0 || k.indexOf('__reactInternalInstance') === 0; }) : null;
    var cur = key ? row[key] : null;
    var thread = null, projectPath = null;
    while (cur) {
      var props = cur.memoizedProps;
      if (props && props.thread && props.thread.id) { thread = props.thread; projectPath = props.thread.projectPath || props.projectPath; break; }
      cur = cur.return;
    }
    if (thread) post({ type: 'fb-sidebar-open-thread', threadId: thread.id, projectPath: projectPath });
  }
  function pressSelector(el) {
    if (!el || !el.closest) return null;
    if (el.closest('.sidebar-projects-home')) return '.sidebar-projects-home';
    if (el.closest('.sidebar-new-chat')) return '.sidebar-new-chat:not(.sidebar-projects-home)';
    if (el.closest('.sidebar-search-button')) return '.sidebar-search-button';
    return null;
  }
  // The rail above the menu is Freebuff's own, so a destination travels by
  // the label the app gave it (Home, Sites, Settings, ...) instead of a list
  // this extension would have to keep in step.
  function railLabel(el) {
    var btn = el && el.closest ? el.closest('.shell-navigation button.shell-nav-button') : null;
    return btn ? btn.getAttribute('aria-label') : null;
  }
  function handleMenuPress(e) {
    var label = railLabel(e && e.target);
    var target = label ? null : pressSelector(e && e.target);
    if (!label && !target) return;
    // The tab opens these pages; the menu copy must not navigate itself.
    e.preventDefault();
    e.stopPropagation();
    if (e.stopImmediatePropagation) e.stopImmediatePropagation();
    if (label) post({ type: 'fb-sidebar-nav', label: label });
    else post({ type: 'fb-sidebar-press', selector: target });
  }
  document.addEventListener('click', handleThreadClick, true);
  document.addEventListener('click', handleMenuPress, true);
  // No Freebuff tooltip inside the side bar copy explains a rail icon, so
  // carry the app's own label as the native title.
  function labelRail() {
    var buttons = document.querySelectorAll('.shell-navigation button.shell-nav-button[aria-label]');
    for (var i = 0; i < buttons.length; i++) {
      var b = buttons[i];
      if (!b.getAttribute('title')) b.setAttribute('title', b.getAttribute('aria-label'));
    }
  }
  labelRail();
  setInterval(labelRail, 2000);
  var obs = new MutationObserver(function () {
    if (document.querySelector('.thread-transcript')) post({ type: 'fb-sidebar-reload' });
  });
  try { obs.observe(document.body, { childList: true, subtree: true }); } catch (e) {}
  // Below 820px Freebuff starts with its left menu collapsed (the aside is
  // width 0, inert and aria-hidden), which leaves the side bar copy mostly
  // empty. Press Freebuff's own expand button until the menu stays open: the
  // button only exists after the app renders, so one shot on load is too
  // early.
  function expand() {
    var aside = document.querySelector('.project-sidebar');
    if (!aside) return false;
    if (aside.getAttribute('data-collapsed') === 'true' || aside.hasAttribute('inert')) {
      var btn = document.querySelector('.shell-sidebar-toggle[aria-label="Expand left sidebar"]') ||
        document.querySelector('button[aria-label="Expand left sidebar"]');
      if (btn) try { btn.click(); } catch (e) {}
    }
    return aside.getAttribute('data-collapsed') !== 'true';
  }
  var expandTries = 0;
  var expandTimer = setInterval(function () {
    expandTries += 1;
    if (expand() || expandTries > 40) clearInterval(expandTimer);
  }, 500);
  window.addEventListener('load', expand);
})();
</script>`

// The side bar copy shows the menu alone: the app's own drawer is forced
// open and the chat area is hidden so the webview is filled instead of
// showing empty space around a closed drawer. Freebuff's icon rail is kept
// and turned into a compact header row, so the destinations the Owner asked
// for are the app's own (read from its DOM, not copied or guessed). The tab
// copy gets none of this.
const SIDEBAR_CSS = `<style>
  html, body, #root { height: 100% !important; }
  .shell-tab-row { display: none !important; }
  .shell-navigation {
    position: fixed !important;
    top: 0 !important;
    left: 0 !important;
    right: 0 !important;
    bottom: auto !important;
    width: auto !important;
    height: 40px !important;
    flex-direction: row !important;
    align-items: center !important;
    justify-content: flex-start !important;
    gap: 4px !important;
    padding: 0 6px !important;
    margin: 0 !important;
    background: var(--shell-base, #292b2a) !important;
    border-bottom: 1px solid rgba(128, 128, 128, 0.25) !important;
    z-index: 1200 !important;
    overflow: hidden !important;
  }
  .shell-navigation-top, .shell-navigation-bottom {
    display: flex !important;
    flex-direction: row !important;
    align-items: center !important;
    gap: 4px !important;
  }
  .shell-navigation-bottom { margin-left: auto !important; }
  .workspace-frame { position: fixed !important; inset: 0 !important; }
  .workspace-frame-content > *:not(.project-sidebar) { display: none !important; }
  .workspace-frame-edge { display: none !important; }
  .project-sidebar-backdrop, .project-sidebar-resize-handle { display: none !important; }
  aside.project-sidebar {
    position: fixed !important;
    inset: 40px 0 0 0 !important;
    width: 100% !important;
    max-width: none !important;
    flex-basis: auto !important;
    visibility: visible !important;
    opacity: 1 !important;
    transform: none !important;
    z-index: 1000 !important;
    background: var(--shell-base, #292b2a);
  }
  .project-sidebar-content { width: 100% !important; }
</style>`

async function loadSidebar(context, view) {
  if (!view) return
  const webview = view.webview
  sidebarWebviews.add(webview)
  closeWebviewConnections(webview)
  beginPageTransition(webview)
  const base = runtimeUrl()
  const origin = originOf(base)
  // Preflight: is there an anchor thread?
  let anchor = null
  try {
    const r = await fetch(base + '/api/workspace/bootstrap', { signal: AbortSignal.timeout(5000) })
    if (r.ok) {
      const j = await r.json().catch(() => null)
      anchor = findAnchorTab(j)
    }
  } catch (e) {}
  if (!anchor) {
    try { webview.html = noAnchorPage() } catch (e) {}
    return
  }
  const page = newPageToken()
  const setPage = (html) => {
    if (sidebarView === view) {
      try { webview.html = html + '\\n<!-- freebuff:' + Date.now().toString(36) + Math.random().toString(36).slice(2, 6) + ' -->' } catch (e) {}
    }
  }
  try {
    const html = await buildHtml(context, webview, page, base, { earlyScript: DESKTOP_SHIM })
    if (sidebarView !== view) return
    beginPage(webview, page, origin)
    let out = html
    if (out.includes('</head>')) out = out.replace('</head>', SIDEBAR_CSS + '\n</head>')
    else out = SIDEBAR_CSS + out
    if (out.includes('</body>')) out = out.replace('</body>', SIDEBAR_SCRIPT + '\\n</body>')
    else out = out + SIDEBAR_SCRIPT
    setPage(out)
  } catch (e) {
    if (sidebarView !== view) return
    if (e instanceof UnsupportedVersion) {
      setPage(errorPage('Unsupported Freebuff version: ' + e.message + '. This extension supports ' + SUPPORTED_VERSION + '.'))
    } else {
      setPage(errorPage('Freebuff runtime unreachable: ' + String((e && e.message) || e)))
    }
  }
}

function noAnchorPage() {
  return `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline';"><style>
    body { font: 13px var(--vscode-font-family); color: var(--vscode-foreground); padding: 10px; }
    button { width: 100%; padding: 6px 10px; background: var(--vscode-button-background); color: var(--vscode-button-foreground); border: none; border-radius: 3px; cursor: pointer; }
    button:hover { background: var(--vscode-button-hoverBackground); }
    p { opacity: .85; }
    </style></head><body>
    <p>No chats yet. Open the Freebuff tab to start one; the menu shows here afterwards.</p>
    <button id="open">Open Freebuff</button>
    <script>
      const vscode = acquireVsCodeApi();
      document.getElementById('open').onclick = () => vscode.postMessage({ type: 'open' });
    </script>
  </body></html>`
}

async function switchRuntime(context, url) {
  // Thread ids and menu presses belong to the old runtime: replaying them
  // into the new one would open another runtime's thread.
  pendingOpenThread = null
  pendingPress = null
  pendingNav = null
  tabPageReady = false
  await cfg().update('runtimeUrl', url, vscode.ConfigurationTarget.Global)
  if (tabPanel) {
    tabPanel.webview.html = errorPage('Switching runtime…')
    loadTab(context)
  }
  if (sidebarView) {
    loadSidebar(context, sidebarView)
  }
}

function openThreadInTab(context, threadId, projectPath) {
  if (!threadId) return
  if (tabPanel && tabPageReady) {
    // The page is listening: deliver now and queue nothing, so a later
    // reload cannot reopen this thread.
    postTo(tabPanel.webview, { type: 'fb-open-thread', threadId, projectPath })
    try { tabPanel.reveal(vscode.ViewColumn.One, false) } catch (e) {}
    return
  }
  pendingOpenThread = { threadId, projectPath }
  if (tabPanel) {
    try { tabPanel.reveal(vscode.ViewColumn.One, false) } catch (e) {}
  } else {
    openTab(context)
  }
}

function pressMenuInTab(context, selector) {
  if (PRESS_SELECTORS.indexOf(selector) === -1) return
  if (tabPanel && tabPageReady) {
    // The page is listening: deliver now and queue nothing, so a later
    // reload cannot re-press this control.
    postTo(tabPanel.webview, { type: 'fb-press', selector })
    try { tabPanel.reveal(vscode.ViewColumn.One, false) } catch (e) {}
    return
  }
  pendingPress = selector
  if (tabPanel) {
    try { tabPanel.reveal(vscode.ViewColumn.One, false) } catch (e) {}
  } else {
    openTab(context)
  }
}

// A rail destination (Home, Sites, Settings, ...) opens in the tab, never in
// the side bar copy: the side bar stays chat-pane-free.
function pressNavInTab(context, label) {
  if (!navSelector(label)) return
  if (tabPanel && tabPageReady) {
    // The page is listening: deliver now and queue nothing, so a later reload
    // cannot re-press this destination.
    postTo(tabPanel.webview, { type: 'fb-nav', label })
    try { tabPanel.reveal(vscode.ViewColumn.One, false) } catch (e) {}
    return
  }
  pendingNav = label
  if (tabPanel) {
    try { tabPanel.reveal(vscode.ViewColumn.One, false) } catch (e) {}
  } else {
    openTab(context)
  }
}

function activate(context) {
  context.subscriptions.push(
    vscode.window.registerWebviewViewProvider('freebuff.menu', {
      resolveWebviewView(view) {
        sidebarView = view
        view.webview.options = { enableScripts: true }
        view.onDidDispose(() => {
          sidebarWebviews.delete(view.webview)
          if (sidebarView === view) sidebarView = null
        })
        view.webview.onDidReceiveMessage(async (m) => {
          if (!m || !m.type) return
          // Side-bar actions travel as fb-* messages but are host UI intents,
          // not bridge traffic: handle them before the bridge router.
          if (m.type === 'fb-sidebar-open-thread') {
            openThreadInTab(context, m.threadId, m.projectPath)
            return
          }
          if (m.type === 'fb-sidebar-press') {
            pressMenuInTab(context, m.selector)
            return
          }
          if (m.type === 'fb-sidebar-nav') {
            pressNavInTab(context, m.label)
            return
          }
          if (m.type === 'fb-sidebar-reload') {
            loadSidebar(context, view)
            return
          }
          if (m.type.startsWith('fb-')) {
            handleBridgeMessage(view.webview, m)
            return
          }
          if (m.type === 'open') openTab(context)
        })
        loadSidebar(context, view)
      },
    }),
  )
  context.subscriptions.push(
    vscode.commands.registerCommand('freebuff.open', () => openTab(context)),
    vscode.commands.registerCommand('freebuff.reload', () => {
      // Re-render from the host so the old page's streams are closed first.
      if (tabPanel) loadTab(context)
    }),
    vscode.commands.registerCommand('freebuff.switchRuntime', async () => {
      const primary = runtimeUrl()
      const probes = await Promise.all(candidateRuntimes().map((u) => probeRuntime(u)))
      const items = healthyRuntimes(probes, primary).map((p) => ({
        label: p.url,
        description: p.version ? `version ${p.version}${isSupportedVersion(p.version, SUPPORTED_VERSION) ? '' : ' (unsupported)'}` : '',
        picked: p.url === primary,
      }))
      if (!items.length) {
        vscode.window.showWarningMessage('No healthy Freebuff runtime found.')
        return
      }
      const pick = await vscode.window.showQuickPick(items, { placeHolder: 'Select Freebuff runtime' })
      if (pick) await switchRuntime(context, pick.label)
    }),
  )
}

function deactivate() {
  for (const [, c] of sseClients) {
    try {
      c.ctl.abort()
    } catch (e) {}
  }
  sseClients.clear()
  for (const [, c] of wsClients) {
    try {
      c.ws.close()
    } catch (e) {}
  }
  wsClients.clear()
}

module.exports = { activate, deactivate }

// Test hooks: the page bridge plus the host handlers that need a live
// runtime. Tests stub `vscode` and drive these directly; the packaged
// extension uses only activate/deactivate.
module.exports.__test = { bridgeScript, streamHttp, handleBridgeMessage, closeWebviewConnections, beginPage, beginPageTransition, forgetPages, pageFor, newPageToken, UnsupportedVersion, openThreadInTab, pressMenuInTab, pressNavInTab, navSelector, TAB_CSS, TAB_SCRIPT, SIDEBAR_CSS, switchRuntime, trackSidebarWebview }
