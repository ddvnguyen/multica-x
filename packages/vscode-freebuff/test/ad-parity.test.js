'use strict'
// Ad-call parity: the same steps issued directly (like a browser) and
// through the extension bridge must hit the stub's /api/ad/* endpoints with
// the identical sequence. The stub fakes every /api/** locally; nothing
// reaches a real runtime and no real ad traffic exists. No browser needed:
// the "browser" side is plain fetch, the "tab" side is bridgeScript + the
// host handler against the same stub.
const test = require('node:test')
const assert = require('node:assert/strict')
const vm = require('node:vm')
const http = require('node:http')
const Module = require('node:module')

const STEPS = [
  ['GET', '/api/ad/policy'],
  ['GET', '/api/ad/billboard?placement=sidebar'],
  ['GET', '/api/ads/first-party/creative-image/7'],
  ['POST', '/api/ad/impression', { id: 7 }],
  ['POST', '/api/ad/engagement', { id: 7, viewed: true }],
]

const PIXEL = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==',
  'base64',
)

function startStub() {
  const hits = []
  const server = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://x/')
    const path = u.pathname + u.search
    if (req.url === '/__freebuff/health') {
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true }))
      return
    }
    if (u.pathname.indexOf('/api/') !== 0) {
      res.writeHead(404)
      res.end('stub: not found')
      return
    }
    hits.push(`${req.method} ${path}`)
    const parts = []
    req.on('data', (c) => parts.push(c))
    req.on('end', () => {
      if (/^\/api\/ads\/first-party\/creative-image\//.test(u.pathname)) {
        res.writeHead(200, { 'content-type': 'image/png' })
        res.end(PIXEL)
        return
      }
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true }))
    })
  })
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => resolve({ server, hits, base: `http://127.0.0.1:${server.address().port}` }))
  })
}

let vscodeConfig = {}
const vscodeStub = {
  workspace: { getConfiguration: () => ({ get: (k) => vscodeConfig[k] }) },
  env: {},
  window: {},
  commands: {},
  Uri: { file: (p) => ({ fsPath: p }), parse: (s) => String(s) },
  ViewColumn: { One: 1 },
  ConfigurationTarget: { Global: 1 },
}
const origLoad = Module._load
Module._load = function (request, ...rest) {
  if (request === 'vscode') return vscodeStub
  return origLoad.call(this, request, ...rest)
}
const ext = require('../src/extension')
Module._load = origLoad

function runBridge(stub, page) {
  const sent = []
  const listeners = []
  const window = {
    acquireVsCodeApi: () => ({ postMessage: (m) => sent.push(m) }),
    addEventListener: (t, fn) => {
      if (t === 'message') listeners.push(fn)
    },
    location: { origin: 'https://webview.vscode-cdn.net', host: 'webview.vscode-cdn.net' },
  }
  class FakeImg {
    setAttribute() {}
  }
  const ctx = {
    window,
    HTMLImageElement: FakeImg,
    URL,
    URLSearchParams,
    TextDecoder,
    TextEncoder,
    TextDecoderStream,
    atob,
    btoa,
    Blob,
    FormData,
    Request,
    Response,
    ReadableStream,
    setTimeout: (fn) => 0,
    clearTimeout: () => {},
  }
  vm.createContext(ctx)
  vm.runInContext(ext.__test.bridgeScript(stub, page), ctx)
  return { sent, ctx, deliver: (m) => listeners.forEach((fn) => fn({ data: m })) }
}

async function waitFor(fn, label) {
  const end = Date.now() + 5000
  for (;;) {
    const v = fn()
    if (v) return v
    if (Date.now() > end) throw new Error('timed out waiting for ' + label)
    await new Promise((r) => setTimeout(r, 10))
  }
}

test('bridged tab makes the same ad calls as a direct browser run', async () => {
  const { server, hits, base } = await startStub()
  try {
    for (const [method, url, body] of STEPS) {
      const r = await fetch(base + url, {
        method,
        headers: body ? { 'content-type': 'application/json' } : {},
        body: body ? JSON.stringify(body) : undefined,
      })
      await r.arrayBuffer()
    }
    const direct = [...hits]
    hits.length = 0

    vscodeConfig = { runtimeUrl: base }
    const page = runBridge(base, 'parity-page')
    const claimed = new Set()
    for (const [method, url, body] of STEPS) {
      const p = page.ctx.window.fetch(url, {
        method,
        headers: body ? { 'content-type': 'application/json' } : {},
        body: body ? JSON.stringify(body) : undefined,
      })
      const m = await waitFor(
        () => page.sent.find((x) => x.type === 'fb-http' && !claimed.has(x.id)),
        'bridge post for ' + url,
      )
      claimed.add(m.id)
      const got = []
      const webview = { postMessage: (x) => got.push(x) && undefined }
      ext.__test.beginPage(webview, m.page, base)
      ext.__test.handleBridgeMessage(webview, m)
      await waitFor(
        () => got.some((x) => x.type === 'fb-http-done' || x.type === 'fb-http-error'),
        'host reply for ' + url,
      )
      for (const x of got) page.deliver(x)
      const r = await p
      await r.arrayBuffer()
    }
    assert.deepEqual(hits, direct)
  } finally {
    server.close()
  }
})
