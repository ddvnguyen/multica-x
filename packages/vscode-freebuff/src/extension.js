'use strict'
const fs = require('fs')
const path = require('path')
const vscode = require('vscode')

const SUPPORTED_VERSION = '0.0.188'

let menuView = null
let tabPanel = null
const views = new Map()
let seq = 0
const sseClients = new Map()
const wsClients = new Map()
const httpCtls = new Map()

function runtimeUrl() {
  return (vscode.workspace.getConfiguration('freebuff').get('runtimeUrl') || 'http://127.0.0.1:4320').replace(/\/$/, '')
}
function extraRuntimeUrls() {
  const cfg = vscode.workspace.getConfiguration('freebuff').get('extraRuntimeUrls')
  return Array.isArray(cfg) ? cfg.map((u) => String(u).replace(/\/$/, '')) : []
}
function runtimeOrigin() {
  try { return new URL(runtimeUrl()).origin } catch (e) { return runtimeUrl() }
}
function candidateRuntimes() {
  const set = new Set()
  set.add('http://127.0.0.1:4320')
  set.add(runtimeUrl())
  for (const u of extraRuntimeUrls()) set.add(u)
  return [...set]
}
async function healthCheck(base) {
  try {
    const r = await fetch(base + '/__freebuff/health')
    if (!r.ok) return false
    const j = await r.json().catch(() => null)
    return !!(j && j.ok)
  } catch (e) { return false }
}
async function runtimeVersion(base) {
  try {
    const r = await fetch(base + '/')
    if (!r.ok) return null
    const html = await r.text()
    const m = html.match(/<title[^>]*>([^<]+)<\/title>/i)
    return m ? m[1].trim() : null
  } catch (e) { return null }
}
function cacheDir(context) {
  const d = path.join(context.globalStorageUri.fsPath, 'fb-ui')
  fs.mkdirSync(d, { recursive: true })
  return d
}
async function syncUi(context) {
  const base = runtimeUrl()
  const dir = cacheDir(context)
  const res = await fetch(base + '/')
  if (!res.ok) throw new Error('runtime index answered ' + res.status)
  let html = await res.text()
  const refs = [...html.matchAll(/(src|href)="(\/assets\/[^"]+)"/g)].map((m) => m[2])
  const uniq = [...new Set(refs)]
  for (const r of uniq) {
    const ar = await fetch(base + r)
    if (!ar.ok) throw new Error('asset ' + r + ' answered ' + ar.status)
    const buf = Buffer.from(await ar.arrayBuffer())
    const fp = path.join(dir, r.replace(/^\/assets\//, ''))
    fs.mkdirSync(path.dirname(fp), { recursive: true })
    fs.writeFileSync(fp, buf)
  }
  return { html, assets: uniq }
}
function bridgeScript(runtimeOriginStr) {
  return `(function () {
  var RUNTIME_ORIGIN = ${JSON.stringify(runtimeOriginStr)};
  var vscodeApi = null;
  function api() { if (!vscodeApi && window.acquireVsCodeApi) vscodeApi = window.acquireVsCodeApi(); return vscodeApi; }
  function post(m) { var a = api(); if (a) a.postMessage(m); else setTimeout(function(){ post(m); }, 50); }
  var seq = 0;
  var pendingFetch = {};
  var pendingWs = {};
  function b64ToBytes(s) {
    try { var bin = atob(s); var b = new Uint8Array(bin.length); for (var i = 0; i < bin.length; i++) b[i] = bin.charCodeAt(i); return b; }
    catch (e) { return new Uint8Array(0); }
  }
  function bytesToB64(buf) {
    var b = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
    var s = '';
    for (var i = 0; i < b.length; i++) s += String.fromCharCode(b[i]);
    return btoa(s);
  }
  function fix(u) {
    if (typeof u === 'string' && u.charAt(0) === '/' && u.indexOf('//') !== 0) return u;
    if (typeof u === 'string' && /^https?:\\/\\//.test(u)) {
      var x = new URL(u);
      if (x.origin !== RUNTIME_ORIGIN) throw new Error('refused non-runtime address: ' + x.origin);
      return x.pathname + x.search;
    }
    return u;
  }
  window.fetch = function (input, init) {
    var url = typeof input === 'string' ? input : (input && input.url);
    if (input instanceof URL) url = input.toString();
    var method = (init && init.method) || (input && input.method) || 'GET';
    var headers = (init && init.headers) || ((input && input.headers) || {});
    if (headers && typeof headers.forEach === 'function') { var flat = {}; try { headers.forEach(function (v, k) { flat[k] = v; }); } catch (e) {} headers = flat; }
    var bodyText = null; var bodyB64 = null;
    var bodyInit = (init && init.body !== undefined) ? init.body : (input && input.body);
    if (typeof bodyInit === 'string') bodyText = bodyInit;
    else if (bodyInit instanceof URLSearchParams) bodyText = bodyInit.toString();
    else if (bodyInit instanceof ArrayBuffer) bodyB64 = bytesToB64(bodyInit);
    else if (ArrayBuffer.isView(bodyInit)) bodyB64 = bytesToB64(bodyInit.buffer);
    var signal = (init && init.signal) || (input && input.signal) || null;
    var keepalive = !!(init && init.keepalive);
    var id = 'f' + (++seq);
    return new Promise(function (resolve, reject) {
      var run = function (b64) {
        if (b64) bodyB64 = b64;
        pendingFetch[id] = { resolve: resolve, reject: reject };
        var fixedUrl;
        try { fixedUrl = fix(url); } catch (e) { delete pendingFetch[id]; reject(e); return; }
        if (signal) {
          if (signal.aborted) { delete pendingFetch[id]; reject(signal.reason || new Error('aborted')); return; }
          try { signal.addEventListener('abort', function () { post({ type: 'fb-http-abort', id: id }); }); } catch (e) {}
        }
        post({ type: 'fb-http', id: id, url: fixedUrl, method: method, headers: headers, body: bodyText, bodyB64: bodyB64, keepalive: keepalive });
        setTimeout(function () { if (pendingFetch[id]) { delete pendingFetch[id]; reject(new Error('bridge timeout ' + url)); } }, 60000);
      };
      if (typeof Blob !== 'undefined' && bodyInit instanceof Blob) {
        var r = new FileReader();
        r.onload = function () { run(bytesToB64(r.result)); };
        r.onerror = function () { reject(r.error); };
        r.readAsArrayBuffer(bodyInit);
      } else { run(null); }
    }).then(function (r) {
      var bytes = r.bodyB64 ? b64ToBytes(r.bodyB64) : new Uint8Array(0);
      var resp = {
        ok: r.status >= 200 && r.status < 300,
        status: r.status,
        statusText: r.statusText || '',
        url: url,
        headers: { get: function (n) { var h = r.headers || {}; return h[String(n).toLowerCase()] || null; } },
        text: function () { try { return Promise.resolve(new TextDecoder('utf-8').decode(bytes)); } catch (e) { return Promise.resolve(''); } },
        json: function () { return Promise.resolve().then(function () { return JSON.parse(new TextDecoder('utf-8').decode(bytes) || 'null'); }); },
        arrayBuffer: function () { return Promise.resolve(bytes.buffer); },
      };
      return resp;
    });
  };
  function BridgeEventSource(url) {
    var id = 'e' + (++seq);
    var self = this;
    this.url = url; this.readyState = 0; this.onmessage = null; this.onopen = null; this.onerror = null; this._listeners = {};
    this.addEventListener = function (t, fn) { (self._listeners[t] = self._listeners[t] || []).push(fn); };
    this.close = function () { post({ type: 'fb-sse-close', id: id }); };
    pendingWs[id] = this;
    var fixed;
    try { fixed = fix(url); } catch (e) { setTimeout(function(){ if (self.onerror) self.onerror({}); }, 0); return; }
    post({ type: 'fb-sse-open', id: id, url: fixed });
  }
  window.EventSource = BridgeEventSource;
  function BridgeSocket(url, protocols) {
    var id = 'w' + (++seq);
    var self = this;
    this.url = url; this.readyState = 0; this.onmessage = null; this.onopen = null; this.onerror = null; this.onclose = null; this._listeners = {};
    this.binaryType = 'arraybuffer';
    this.addEventListener = function (t, fn) { (self._listeners[t] = self._listeners[t] || []).push(fn); };
    this.send = function (d) {
      if (typeof d === 'string') post({ type: 'fb-ws-send', id: id, data: d, binary: false });
      else if (d instanceof ArrayBuffer || ArrayBuffer.isView(d)) post({ type: 'fb-ws-send', id: id, data: bytesToB64(d instanceof ArrayBuffer ? d : d.buffer), binary: true });
    };
    this.close = function () { post({ type: 'fb-ws-close', id: id }); };
    pendingWs[id] = this;
    var fixed;
    try { fixed = fix(String(url)); } catch (e) { setTimeout(function(){ if (self.onerror) self.onerror({}); }, 0); return; }
    post({ type: 'fb-ws-open', id: id, url: fixed });
  }
  window.WebSocket = BridgeSocket;
  window.open = function (u) { post({ type: 'fb-open-external', url: u }); return null; };
  function fire(obj, type, ev) {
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
    if (m.type === 'fb-ev-open') { var s = pendingWs[m.id]; if (s) { s.readyState = 1; fire(s, 'open', {}); } return; }
    if (m.type === 'fb-ev-message') { var s2 = pendingWs[m.id]; if (s2) { var data = m.binary ? b64ToBytes(m.data).buffer : m.data; fire(s2, 'message', { data: data }); } return; }
    if (m.type === 'fb-ev-error') { var s3 = pendingWs[m.id]; if (s3) fire(s3, 'error', {}); return; }
    if (m.type === 'fb-ev-close') { var s4 = pendingWs[m.id]; if (s4) { s4.readyState = 3; fire(s4, 'close', {}); delete pendingWs[m.id]; } return; }
    if (m.type === 'fb-cmd') { if (m.action === 'reload') { location.reload(); return; } return; }
  });
})();`
}
async function buildHtml(context, webview) {
  const { html } = await syncUi(context)
  const distUri = vscode.Uri.joinPath(context.globalStorageUri, 'fb-ui')
  let out = html
  out = out.replace(/(src|href)="\/assets\/([^"]+)"/g, (m, attr, file) => {
    const uri = webview.asWebviewUri(vscode.Uri.joinPath(distUri, file))
    return `${attr}="${uri}"`
  })
  const csp = [
    "default-src 'none'",
    `script-src 'unsafe-inline' ${webview.cspSource}`,
    `style-src 'unsafe-inline' ${webview.cspSource}`,
    `img-src ${webview.cspSource} data: blob:`,
    `font-src ${webview.cspSource} data:`,
    `media-src ${webview.cspSource} data: blob:`,
    "connect-src 'none'",
    `frame-src ${webview.cspSource} data: blob:`,
  ].join('; ')
  out = out.replace('</head>', `<meta http-equiv="Content-Security-Policy" content="${csp}">\n</head>`)
  const boot = `<script>${bridgeScript(runtimeOrigin())}</` + `script>`
  out = out.includes('</body>') ? out.replace('</body>', `${boot}\n</body>`) : out + boot
  return out
}
function hostFetch(id, url, method, headers, body, bodyB64) {
  const base = runtimeUrl()
  if (!url.startsWith('/')) url = '/' + url
  const target = base + url
  let t
  try { t = new URL(target) } catch (e) { return Promise.resolve({ ok: false, message: 'bad url' }) }
  const hh = {}
  if (headers && typeof headers === 'object' && !Array.isArray(headers)) {
    for (const [k, v] of Object.entries(headers)) {
      const l = k.toLowerCase()
      if (l === 'host' || l === 'origin' || l === 'referer' || l === 'content-length' || l === 'accept-encoding') continue
      hh[l] = v
    }
  }
  hh.host = t.host
  hh.origin = base
  const ctl = new AbortController()
  if (id) httpCtls.set(id, ctl)
  let bodyBuf = undefined
  if (bodyB64) bodyBuf = Buffer.from(bodyB64, 'base64')
  else if (method && method !== 'GET' && method !== 'HEAD' && body) bodyBuf = body
  return fetch(target, { method: method || 'GET', headers: hh, body: (method !== 'GET' && method !== 'HEAD') ? bodyBuf : undefined, signal: ctl.signal })
    .then(async (r) => {
      const buf = Buffer.from(await r.arrayBuffer())
      const rh = {}
      r.headers.forEach((v, k) => { rh[k.toLowerCase()] = v })
      return { ok: true, status: r.status, statusText: r.statusText, headers: rh, bodyB64: buf.toString('base64') }
    })
    .catch((e) => ({ ok: false, message: String((e && e.message) || e) }))
    .finally(() => { if (id) httpCtls.delete(id) })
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
    if (c) { try { c.abort() } catch (e) {} httpCtls.delete(m.id) }
    return
  }
  if (m.type === 'fb-sse-open') {
    const base = runtimeUrl()
    const url = m.url.startsWith('/') ? base + m.url : base + '/' + m.url
    const ctl = new AbortController()
    sseClients.set(m.id, { webview, ctl })
    const t = new URL(url)
    fetch(url, { headers: { host: t.host, origin: base, accept: 'text/event-stream' }, signal: ctl.signal })
      .then(async (r) => {
        if (!r.ok || !r.body) { webview.postMessage({ type: 'fb-ev-error', id: m.id }); return }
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
            const lines = chunk.split('\n').filter((l) => l.startsWith('data:'))
            const data = lines.map((l) => l.slice(5).trim()).join('\n')
            if (data) webview.postMessage({ type: 'fb-ev-message', id: m.id, data: data, binary: false })
          }
        }
        webview.postMessage({ type: 'fb-ev-close', id: m.id })
      })
      .catch(() => { webview.postMessage({ type: 'fb-ev-error', id: m.id }) })
    return
  }
  if (m.type === 'fb-sse-close') {
    const c = sseClients.get(m.id)
    if (c) { try { c.ctl.abort() } catch (e) {} sseClients.delete(m.id) }
    return
  }
  if (m.type === 'fb-ws-open') {
    let Ws
    try { Ws = require('ws') } catch (e) { webview.postMessage({ type: 'fb-ev-error', id: m.id }); return }
    const base = runtimeUrl()
    let target = base + (m.url.startsWith('/') ? m.url : '/' + m.url)
    target = target.replace(/^http/, 'ws')
    const t = new URL(target)
    try {
      const ws = new Ws(target, { headers: { host: t.host, origin: base } })
      wsClients.set(m.id, { webview, ws })
      ws.on('open', () => webview.postMessage({ type: 'fb-ev-open', id: m.id }))
      ws.on('message', (d) => {
        if (typeof d === 'string') webview.postMessage({ type: 'fb-ev-message', id: m.id, data: d, binary: false })
        else webview.postMessage({ type: 'fb-ev-message', id: m.id, data: Buffer.from(d).toString('base64'), binary: true })
      })
      ws.on('error', () => webview.postMessage({ type: 'fb-ev-error', id: m.id }))
      ws.on('close', () => { webview.postMessage({ type: 'fb-ev-close', id: m.id }); wsClients.delete(m.id) })
    } catch (e) { webview.postMessage({ type: 'fb-ev-error', id: m.id }) }
    return
  }
  if (m.type === 'fb-ws-send') {
    const c = wsClients.get(m.id)
    if (c) {
      try {
        if (m.binary) c.ws.send(Buffer.from(m.data, 'base64'))
        else c.ws.send(m.data)
      } catch (e) {}
    }
    return
  }
  if (m.type === 'fb-ws-close') {
    const c = wsClients.get(m.id)
    if (c) { try { c.ws.close() } catch (e) {} wsClients.delete(m.id) }
    return
  }
  if (m.type === 'fb-open-external') {
    if (m.url) { try { vscode.env.openExternal(vscode.Uri.parse(String(m.url))) } catch (e) {} }
    return
  }
}
function ensureTab(context) {
  if (tabPanel) { tabPanel.reveal(vscode.ViewColumn.One, false); return tabPanel }
  tabPanel = vscode.window.createWebviewPanel('freebuff.tab', 'Freebuff', vscode.ViewColumn.One, {
    enableScripts: true,
    retainContextWhenHidden: true,
    localResourceRoots: [vscode.Uri.joinPath(context.globalStorageUri, 'fb-ui')],
  })
  views.set('main', tabPanel.webview)
  tabPanel.onDidDispose(() => { tabPanel = null; views.delete('main') })
  tabPanel.webview.onDidReceiveMessage((m) => {
    if (m && m.type && m.type.startsWith('fb-')) { handleBridgeMessage(tabPanel.webview, m); return }
  })
  runtimeVersion(runtimeUrl()).then((v) => {
    if (v && v !== SUPPORTED_VERSION) {
      if (tabPanel) tabPanel.webview.html = `<body style="font:13px sans-serif;padding:16px">Unsupported Freebuff version: ${v}. Supported: ${SUPPORTED_VERSION}.</body>`
      return
    }
    buildHtml(context, tabPanel.webview).then(
      (html) => { if (tabPanel) tabPanel.webview.html = html },
      (e) => { if (tabPanel) tabPanel.webview.html = `<body style="font:13px sans-serif;padding:16px">Freebuff runtime unreachable: ${String((e && e.message) || e)}</body>` },
    )
  })
  return tabPanel
}
function activate(context) {
  context.subscriptions.push(
    vscode.window.registerWebviewViewProvider('freebuff.menu', {
      async resolveWebviewView(view) {
        menuView = view
        view.webview.options = { enableScripts: true, localResourceRoots: [vscode.Uri.joinPath(context.globalStorageUri, 'fb-ui')] }
        views.set('sidebar', view.webview)
        view.onDidDispose(() => views.delete('sidebar'))
        view.webview.onDidReceiveMessage((m) => {
          if (m && m.type === 'open') ensureTab(context)
        })
        view.webview.html = `<!doctype html><html><body style="font:13px sans-serif;padding:12px">
          <button id="open" style="padding:8px 12px">Open Freebuff</button>
          <p style="opacity:.7;margin-top:8px;font-size:12px">Runtime: ${runtimeUrl()}</p>
          <script>const vscode=acquireVsCodeApi();document.getElementById('open').onclick=()=>vscode.postMessage({type:'open'});</script>
        </body></html>`
      },
    }),
  )
  context.subscriptions.push(
    vscode.commands.registerCommand('freebuff.open', () => ensureTab(context)),
    vscode.commands.registerCommand('freebuff.reload', () => {
      if (tabPanel) tabPanel.webview.postMessage({ type: 'fb-cmd', action: 'reload' })
    }),
    vscode.commands.registerCommand('freebuff.switchRuntime', async () => {
      const cands = candidateRuntimes()
      const checks = await Promise.all(cands.map(async (u) => ({ url: u, ok: await healthCheck(u), version: await runtimeVersion(u) })))
      const items = checks.filter((c) => c.ok).map((c) => ({
        label: c.url,
        description: c.version ? `version ${c.version}${c.version === SUPPORTED_VERSION ? '' : ' (unsupported)'}` : '',
        picked: c.url === runtimeUrl(),
      }))
      if (!items.length) { vscode.window.showWarningMessage('No healthy Freebuff runtimes found.'); return }
      const pick = await vscode.window.showQuickPick(items, { placeHolder: 'Select Freebuff runtime' })
      if (!pick) return
      const cfg = vscode.workspace.getConfiguration('freebuff')
      await cfg.update('runtimeUrl', pick.label, vscode.ConfigurationTarget.Global)
      if (tabPanel) {
        tabPanel.webview.html = `<body style="font:13px sans-serif;padding:16px">Switching runtime…</body>`
        const v = await runtimeVersion(pick.label)
        if (v && v !== SUPPORTED_VERSION) {
          tabPanel.webview.html = `<body style="font:13px sans-serif;padding:16px">Unsupported Freebuff version: ${v}. Supported: ${SUPPORTED_VERSION}.</body>`
          return
        }
        try {
          const html = await buildHtml(context, tabPanel.webview)
          if (tabPanel) tabPanel.webview.html = html
        } catch (e) {
          if (tabPanel) tabPanel.webview.html = `<body style="font:13px sans-serif;padding:16px">Freebuff runtime unreachable: ${String((e && e.message) || e)}</body>`
        }
      }
    }),
  )
  const interval = setInterval(() => {
    if (menuView) {
      try { menuView.webview.html = menuView.webview.html } catch (e) {}
    }
  }, 15000)
  context.subscriptions.push({ dispose: () => clearInterval(interval) })
}
function deactivate() {
  for (const [, c] of sseClients) { try { c.ctl.abort() } catch (e) {} }
  sseClients.clear()
  for (const [, c] of wsClients) { try { c.ws.close() } catch (e) {} }
  wsClients.clear()
}
module.exports = { activate, deactivate }