'use strict'
const fs = require('fs')
const path = require('path')
const vscode = require('vscode')
const {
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
} = require('./lib')

const SUPPORTED_VERSION = '0.0.188'
const CACHE_MARKER = 'mirror.json'
const REFRESH_MS = 15000

class UnsupportedVersion extends Error {}

let sidebarView = null
let tabPanel = null
let refreshTimer = null
const sseClients = new Map()
const wsClients = new Map()
const httpCtls = new Map()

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
function runtimeOrigin() {
  try {
    return new URL(runtimeUrl()).origin
  } catch (e) {
    return runtimeUrl()
  }
}
function candidateRuntimes() {
  const set = new Set(['http://127.0.0.1:4320', runtimeUrl()])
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
  const dir = path.join(context.globalStorageUri.fsPath, 'freebuff-ui')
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
async function mirrorUi(context, version) {
  const base = runtimeUrl()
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

function bridgeScript(origin) {
  return `(function () {
  var RUNTIME_ORIGIN = ${JSON.stringify(origin)};
  var resolveRuntimeUrl = ${resolveRuntimeUrl.toString()};
  var vscodeApi = null;
  function api() { if (!vscodeApi && window.acquireVsCodeApi) vscodeApi = window.acquireVsCodeApi(); return vscodeApi; }
  function post(m) { var a = api(); if (a) a.postMessage(m); else setTimeout(function () { post(m); }, 50); }
  var seq = 0;
  var pendingFetch = {};
  var pendingWs = {};
  function bytesToB64(src) {
    var b = src instanceof ArrayBuffer ? new Uint8Array(src) : new Uint8Array(src.buffer, src.byteOffset, src.byteLength);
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
  window.fetch = function (input, init) {
    var url = typeof input === 'string' ? input : (input && input.url);
    if (input instanceof URL) url = input.toString();
    var method = (init && init.method) || (input && input.method) || 'GET';
    var headers = (init && init.headers) || ((input && input.headers) || {});
    if (headers && typeof headers.forEach === 'function') { var flat = {}; try { headers.forEach(function (v, k) { flat[k] = v; }); } catch (e) {} headers = flat; }
    var bodyText = null, bodyB64 = null;
    var bodyInit = (init && init.body !== undefined) ? init.body : (input && input.body);
    if (typeof bodyInit === 'string') bodyText = bodyInit;
    else if (bodyInit instanceof URLSearchParams) bodyText = bodyInit.toString();
    else if (bodyInit instanceof ArrayBuffer) bodyB64 = bytesToB64(bodyInit);
    else if (ArrayBuffer.isView(bodyInit)) bodyB64 = bytesToB64(bodyInit);
    var signal = (init && init.signal) || (input && input.signal) || null;
    var keepalive = !!(init && init.keepalive);
    var id = 'f' + (++seq);
    return new Promise(function (resolve, reject) {
      var run = function (b64) {
        if (b64) bodyB64 = b64;
        pendingFetch[id] = { resolve: resolve, reject: reject };
        var target;
        try { target = resolveRuntimeUrl(url, RUNTIME_ORIGIN); } catch (e) { delete pendingFetch[id]; reject(e); return; }
        if (signal) {
          if (signal.aborted) { delete pendingFetch[id]; reject(signal.reason || new Error('aborted')); return; }
          try { signal.addEventListener('abort', function () { post({ type: 'fb-http-abort', id: id }); }); } catch (e) {}
        }
        post({ type: 'fb-http', id: id, url: target, method: method, headers: headers, body: bodyText, bodyB64: bodyB64, keepalive: keepalive });
        setTimeout(function () { if (pendingFetch[id]) { delete pendingFetch[id]; reject(new Error('bridge timeout ' + url)); } }, 120000);
      };
      if (typeof Blob !== 'undefined' && bodyInit instanceof Blob) {
        var r = new FileReader();
        r.onload = function () { run(bytesToB64(r.result)); };
        r.onerror = function () { reject(r.error); };
        r.readAsArrayBuffer(bodyInit);
      } else { run(null); }
    }).then(function (r) {
      var bytes = r.bodyB64 ? b64ToBytes(r.bodyB64) : new Uint8Array(0);
      var headerMap = r.headers || {};
      var ct = headerMap['content-type'] || '';
      var resp = {
        ok: r.status >= 200 && r.status < 300,
        status: r.status,
        statusText: r.statusText || '',
        url: url,
        redirected: false,
        type: 'basic',
        headers: { get: function (n) { return headerMap[String(n).toLowerCase()] || null; }, has: function (n) { return !!headerMap[String(n).toLowerCase()]; } },
        text: function () { return Promise.resolve(new TextDecoder('utf-8').decode(bytes)); },
        json: function () { return Promise.resolve().then(function () { return JSON.parse(new TextDecoder('utf-8').decode(bytes) || 'null'); }); },
        arrayBuffer: function () { return Promise.resolve(bytes.buffer); },
        blob: function () { return Promise.resolve(new Blob([bytes], { type: ct })); },
      };
      return resp;
    });
  };
  function BridgeEventSource(url) {
    var id = 'e' + (++seq);
    var self = this;
    this.url = String(url); this.readyState = 0; this.onmessage = null; this.onopen = null; this.onerror = null; this._listeners = {};
    this.addEventListener = function (t, fn) { (self._listeners[t] = self._listeners[t] || []).push(fn); };
    this.removeEventListener = function (t, fn) { self._listeners[t] = (self._listeners[t] || []).filter(function (f) { return f !== fn; }); };
    this.close = function () { self.readyState = 2; post({ type: 'fb-sse-close', id: id }); };
    pendingWs[id] = this;
    var target;
    try { target = resolveRuntimeUrl(String(url), RUNTIME_ORIGIN); } catch (e) { setTimeout(function () { if (self.onerror) self.onerror({}); }, 0); return; }
    post({ type: 'fb-sse-open', id: id, url: target });
  }
  window.EventSource = BridgeEventSource;
  function BridgeSocket(url, protocols) {
    var id = 'w' + (++seq);
    var self = this;
    this.url = String(url); this.readyState = 0; this.protocol = ''; this.onmessage = null; this.onopen = null; this.onerror = null; this.onclose = null; this._listeners = {};
    this.binaryType = 'arraybuffer';
    this.addEventListener = function (t, fn) { (self._listeners[t] = self._listeners[t] || []).push(fn); };
    this.removeEventListener = function (t, fn) { self._listeners[t] = (self._listeners[t] || []).filter(function (f) { return f !== fn; }); };
    this.send = function (d) {
      if (typeof d === 'string') post({ type: 'fb-ws-send', id: id, data: d, binary: false });
      else if (d instanceof ArrayBuffer || ArrayBuffer.isView(d)) post({ type: 'fb-ws-send', id: id, data: bytesToB64(d), binary: true });
    };
    this.close = function () { self.readyState = 2; post({ type: 'fb-ws-close', id: id }); };
    pendingWs[id] = this;
    var target;
    try { target = resolveRuntimeUrl(String(url), RUNTIME_ORIGIN); } catch (e) { setTimeout(function () { if (self.onerror) self.onerror({}); }, 0); return; }
    post({ type: 'fb-ws-open', id: id, url: target });
  }
  window.WebSocket = BridgeSocket;
  window.open = function (u) { post({ type: 'fb-open-external', url: String(u) }); return null; };
  // Images the app points at the runtime (avatars, ad creatives) are fetched
  // through the bridge and handed to the page as blob URLs.
  var imgSrc = Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, 'src');
  if (imgSrc && imgSrc.set) {
    Object.defineProperty(HTMLImageElement.prototype, 'src', {
      configurable: true,
      get: function () { return imgSrc.get.call(this); },
      set: function (value) {
        var el = this;
        var target = typeof value === 'string' && value.charAt(0) === '/' && value.charAt(1) !== '/';
        if (!target) { imgSrc.set.call(el, value); return; }
        fetch(value).then(function (res) {
          if (!res.ok) return null;
          return res.blob().then(function (blob) { imgSrc.set.call(el, URL.createObjectURL(blob)); });
        }).catch(function () {});
      },
    });
  }
  function dispatch(obj, type, ev) {
    try { if (type === 'message' && obj.onmessage) obj.onmessage(ev); } catch (e) {}
    try { if (type === 'open' && obj.onopen) obj.onopen(ev); } catch (e) {}
    try { if (type === 'error' && obj.onerror) obj.onerror(ev); } catch (e) {}
    try { if (type === 'close' && obj.onclose) obj.onclose(ev); } catch (e) {}
    (obj._listeners[type] || []).forEach(function (fn) { try { fn(ev); } catch (e) {} });
  }
  window.addEventListener('message', function (e) {
    var m = e.data;
    if (!m || !m.type) return;
    if (m.type === 'fb-http-result') { var p = pendingFetch[m.id]; if (p) { delete pendingFetch[m.id]; p.resolve(m); } return; }
    if (m.type === 'fb-http-error') { var q = pendingFetch[m.id]; if (q) { delete pendingFetch[m.id]; q.reject(new Error(m.message)); } return; }
    if (m.type === 'fb-ev-open') { var s = pendingWs[m.id]; if (s) { s.readyState = 1; dispatch(s, 'open', {}); } return; }
    if (m.type === 'fb-ev-message') { var s2 = pendingWs[m.id]; if (s2) { var data = m.binary ? b64ToBytes(m.data).buffer : m.data; dispatch(s2, m.event || 'message', { data: data, type: m.event || 'message' }); } return; }
    if (m.type === 'fb-ev-error') { var s3 = pendingWs[m.id]; if (s3) dispatch(s3, 'error', {}); return; }
    if (m.type === 'fb-ev-close') { var s4 = pendingWs[m.id]; if (s4) { s4.readyState = 3; dispatch(s4, 'error', {}); dispatch(s4, 'close', {}); delete pendingWs[m.id]; } return; }
    if (m.type === 'fb-cmd' && m.action === 'reload') { location.reload(); return; }
  });
})();`
}

async function buildHtml(context, webview) {
  const version = await readVersion(runtimeUrl())
  if (version === null) throw new Error('runtime did not answer on ' + runtimeUrl())
  if (!isSupportedVersion(version, SUPPORTED_VERSION)) throw new UnsupportedVersion(version)
  const mirrored = await mirrorUi(context, version)
  const served = path.join(mirrored.dir, 'serve')
  const rootUri = webview.asWebviewUri(vscode.Uri.file(served)).toString().replace(/\/+$/, '')
  await materialize(mirrored.dir, mirrored.html, runtimeUrl(), rootUri)
  let out = rewriteHtml(mirrored.html, rootUri)
  const csp = buildCsp(webview.cspSource)
  out = out.replace('</head>', `<meta http-equiv="Content-Security-Policy" content="${csp}">\n</head>`)
  const boot = `<script>${bridgeScript(runtimeOrigin())}</` + `script>`
  out = out.includes('</body>') ? out.replace('</body>', `${boot}\n</body>`) : out + boot
  webview.options = { enableScripts: true, localResourceRoots: [vscode.Uri.file(served)] }
  return out
}

function errorPage(message) {
  return `<body style="font:13px var(--vscode-font-family);padding:16px;color:var(--vscode-foreground)">${message}</body>`
}

function hostFetch(id, rawUrl, method, headers, body, bodyB64) {
  let target
  try {
    target = resolveHostTarget(runtimeUrl(), rawUrl)
  } catch (e) {
    return Promise.resolve({ ok: false, message: String(e.message) })
  }
  const hh = {}
  if (headers && typeof headers === 'object') {
    for (const [k, v] of Object.entries(headers)) {
      const l = k.toLowerCase()
      if (l === 'host' || l === 'origin' || l === 'referer' || l === 'content-length' || l === 'accept-encoding') continue
      hh[l] = v
    }
  }
  const u = new URL(target)
  hh.host = u.host
  hh.origin = runtimeOrigin()
  const ctl = new AbortController()
  if (id) httpCtls.set(id, ctl)
  let bodyBuf
  if (bodyB64) bodyBuf = Buffer.from(bodyB64, 'base64')
  else if (method && method !== 'GET' && method !== 'HEAD' && body != null) bodyBuf = body
  return fetch(target, {
    method: method || 'GET',
    headers: hh,
    body: method !== 'GET' && method !== 'HEAD' ? bodyBuf : undefined,
    signal: ctl.signal,
  })
    .then(async (r) => {
      const buf = Buffer.from(await r.arrayBuffer())
      const rh = {}
      r.headers.forEach((v, k) => {
        rh[k.toLowerCase()] = v
      })
      return { ok: true, status: r.status, statusText: r.statusText, headers: rh, bodyB64: buf.toString('base64') }
    })
    .catch((e) => ({ ok: false, message: String((e && e.message) || e) }))
    .finally(() => {
      if (id) httpCtls.delete(id)
    })
}

function handleBridgeMessage(webview, m) {
  if (!m || !m.type) return
  if (m.type === 'fb-http') {
    hostFetch(m.id, m.url, m.method, m.headers, m.body, m.bodyB64).then((r) => {
      if (r.ok) webview.postMessage({ type: 'fb-http-result', id: m.id, status: r.status, statusText: r.statusText, headers: r.headers, bodyB64: r.bodyB64 })
      else webview.postMessage({ type: 'fb-http-error', id: m.id, message: r.message })
    })
    return
  }
  if (m.type === 'fb-http-abort') {
    const c = httpCtls.get(m.id)
    if (c) {
      try {
        c.abort()
      } catch (e) {}
      httpCtls.delete(m.id)
    }
    return
  }
  if (m.type === 'fb-sse-open') {
    let target
    try {
      target = resolveHostTarget(runtimeUrl(), m.url)
    } catch (e) {
      webview.postMessage({ type: 'fb-ev-error', id: m.id })
      return
    }
    const ctl = new AbortController()
    sseClients.set(m.id, { webview, ctl })
    const u = new URL(target)
    fetch(target, { headers: { host: u.host, origin: runtimeOrigin(), accept: 'text/event-stream' }, signal: ctl.signal })
      .then(async (r) => {
        if (!r.ok || !r.body) {
          webview.postMessage({ type: 'fb-ev-error', id: m.id })
          return
        }
        webview.postMessage({ type: 'fb-ev-open', id: m.id })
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
            if (data.length) webview.postMessage({ type: 'fb-ev-message', id: m.id, data: data.join('\n'), event, binary: false })
          }
        }
        webview.postMessage({ type: 'fb-ev-close', id: m.id })
      })
      .catch(() => {
        webview.postMessage({ type: 'fb-ev-error', id: m.id })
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
      webview.postMessage({ type: 'fb-ev-error', id: m.id })
      return
    }
    let target
    try {
      target = resolveHostTarget(runtimeUrl(), m.url).replace(/^http/, 'ws')
    } catch (e) {
      webview.postMessage({ type: 'fb-ev-error', id: m.id })
      return
    }
    const u = new URL(target)
    try {
      const ws = new Ws(target, { headers: { host: u.host, origin: runtimeOrigin() } })
      wsClients.set(m.id, { webview, ws })
      ws.on('open', () => webview.postMessage({ type: 'fb-ev-open', id: m.id }))
      ws.on('message', (d) => {
        if (typeof d === 'string') webview.postMessage({ type: 'fb-ev-message', id: m.id, data: d, binary: false })
        else webview.postMessage({ type: 'fb-ev-message', id: m.id, data: Buffer.from(d).toString('base64'), binary: true })
      })
      ws.on('error', () => webview.postMessage({ type: 'fb-ev-error', id: m.id }))
      ws.on('close', () => {
        webview.postMessage({ type: 'fb-ev-close', id: m.id })
        wsClients.delete(m.id)
      })
    } catch (e) {
      webview.postMessage({ type: 'fb-ev-error', id: m.id })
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
    if (m.url) {
      try {
        vscode.env.openExternal(vscode.Uri.parse(String(m.url)))
      } catch (e) {}
    }
  }
}

async function loadTab(context) {
  const panel = ensureTab(context)
  try {
    const html = await buildHtml(context, panel.webview)
    if (tabPanel === panel) panel.webview.html = html
  } catch (e) {
    if (tabPanel !== panel) return
    if (e instanceof UnsupportedVersion) {
      panel.webview.html = errorPage(`Unsupported Freebuff version: ${e.message}. This extension supports ${SUPPORTED_VERSION}.`)
    } else {
      panel.webview.html = errorPage(`Freebuff runtime unreachable: ${String((e && e.message) || e)}`)
    }
  }
}

function ensureTab(context) {
  if (tabPanel) {
    tabPanel.reveal(vscode.ViewColumn.One, false)
    return tabPanel
  }
  tabPanel = vscode.window.createWebviewPanel('freebuff.tab', 'Freebuff', vscode.ViewColumn.One, {
    enableScripts: true,
    retainContextWhenHidden: true,
  })
  tabPanel.onDidDispose(() => {
    tabPanel = null
  })
  tabPanel.webview.onDidReceiveMessage((m) => {
    if (m && typeof m.type === 'string' && m.type.startsWith('fb-')) handleBridgeMessage(tabPanel.webview, m)
  })
  return tabPanel
}

function openTab(context) {
  ensureTab(context)
  loadTab(context)
}

function sidebarHtml() {
  return `<!doctype html><html><head><meta charset="utf-8"><style>
    body { font: 13px var(--vscode-font-family); color: var(--vscode-foreground); padding: 10px; }
    .row { display: flex; gap: 8px; align-items: center; padding: 6px; border-radius: 4px; cursor: pointer; }
    .row:hover { background: var(--vscode-list-hoverBackground); }
    .row.current { background: var(--vscode-list-activeSelectionBackground); color: var(--vscode-list-activeSelectionForeground); }
    .url { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .version { opacity: .75; }
    .empty { opacity: .75; }
    button { width: 100%; padding: 6px 10px; margin-bottom: 10px; background: var(--vscode-button-background); color: var(--vscode-button-foreground); border: none; border-radius: 3px; cursor: pointer; }
    button:hover { background: var(--vscode-button-hoverBackground); }
  </style></head><body>
    <button id="open">Open Freebuff</button>
    <div id="runtimes"><p class="empty">Looking for runtimes…</p></div>
    <script>
      const vscode = acquireVsCodeApi();
      document.getElementById('open').onclick = () => vscode.postMessage({ type: 'open' });
      document.getElementById('runtimes').addEventListener('click', (e) => {
        const row = e.target.closest('.row');
        if (row && row.dataset.url) vscode.postMessage({ type: 'select', url: row.dataset.url });
      });
      window.addEventListener('message', (e) => {
        const m = e.data;
        if (!m || m.type !== 'runtimes') return;
        const host = document.getElementById('runtimes');
        if (!m.items.length) { host.innerHTML = '<p class="empty">No healthy runtime found.</p>'; return; }
        host.innerHTML = m.items.map((r) =>
          '<div class="row' + (r.current ? ' current' : '') + '" data-url="' + r.url + '" title="' + r.url + '">' +
          '<span class="url">' + r.url + '</span><span class="version">' + (r.version || '') + '</span></div>').join('');
      });
      vscode.postMessage({ type: 'refresh' });
    </script>
  </body></html>`
}

async function refreshSidebar() {
  if (!sidebarView) return
  const primary = runtimeUrl()
  const probes = await Promise.all(candidateRuntimes().map((u) => probeRuntime(u)))
  const items = healthyRuntimes(probes, primary).map((p) => ({ url: p.url, version: p.version, current: p.url === primary }))
  sidebarView.webview.postMessage({ type: 'runtimes', items, primary }).then(undefined, () => {})
}

async function switchRuntime(context, url) {
  await cfg().update('runtimeUrl', url, vscode.ConfigurationTarget.Global)
  await refreshSidebar()
  if (tabPanel) {
    tabPanel.webview.html = errorPage('Switching runtime…')
    loadTab(context)
  }
}

function activate(context) {
  context.subscriptions.push(
    vscode.window.registerWebviewViewProvider('freebuff.menu', {
      resolveWebviewView(view) {
        sidebarView = view
        view.webview.options = { enableScripts: true }
        view.webview.html = sidebarHtml()
        view.onDidDispose(() => {
          if (sidebarView === view) sidebarView = null
        })
        view.webview.onDidReceiveMessage(async (m) => {
          if (!m || !m.type) return
          if (m.type === 'open') openTab(context)
          else if (m.type === 'select' && m.url) switchRuntime(context, String(m.url))
          else if (m.type === 'refresh') refreshSidebar()
        })
        refreshSidebar()
        if (refreshTimer) clearInterval(refreshTimer)
        refreshTimer = setInterval(() => {
          if (sidebarView && sidebarView.visible) refreshSidebar()
        }, REFRESH_MS)
      },
    }),
  )
  context.subscriptions.push(
    vscode.commands.registerCommand('freebuff.open', () => openTab(context)),
    vscode.commands.registerCommand('freebuff.reload', () => {
      if (tabPanel) tabPanel.webview.postMessage({ type: 'fb-cmd', action: 'reload' })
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
  if (refreshTimer) clearInterval(refreshTimer)
  refreshTimer = null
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
