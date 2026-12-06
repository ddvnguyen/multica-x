'use strict'
// Executes the injected page bridge (items 1, 2, 4, 5, 6, 7) and the host
// streaming handlers (items 3, 5, 7) without a browser or code-server.
// Page side runs in a vm context like the review's bridge-run.js; host side
// runs against loopback stub servers. No /api/ad/* call leaves the process.
const test = require('node:test')
const assert = require('node:assert/strict')
const vm = require('node:vm')
const http = require('node:http')
const Module = require('node:module')

const RUNTIME = 'http://127.0.0.1:4320'
const WEBVIEW_ORIGIN = 'https://webview.vscode-cdn.net'

// vscode is stubbed: config is read at call time from vscodeConfig.
let vscodeConfig = {}
const vscodeStub = {
  workspace: { getConfiguration: () => ({ get: (k) => vscodeConfig[k] }) },
  env: { openExternal: () => {} },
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

function runBridge(origin, page = 'test-page') {
  const sent = []
  const listeners = []
  const timers = []
  class FakeImg {
    constructor() {
      this.attr = {}
    }
    setAttribute(k, v) {
      this.attr[k] = v
    }
  }
  const window = {
    acquireVsCodeApi: () => ({ postMessage: (m) => sent.push(m) }),
    addEventListener: (t, fn) => {
      if (t === 'message') listeners.push(fn)
    },
    location: { origin: WEBVIEW_ORIGIN, host: 'webview.vscode-cdn.net' },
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
    setTimeout: (fn, ms) => {
      if (!ms) timers.push(fn)
      return 0
    },
    clearTimeout: () => {},
  }
  vm.createContext(ctx)
  vm.runInContext(ext.__test.bridgeScript(origin, page), ctx)
  return {
    sent,
    ctx,
    flush: () => {
      const fns = timers.splice(0)
      for (const fn of fns) fn()
    },
    deliver: (m) => listeners.forEach((fn) => fn({ data: m })),
  }
}

const tick = async () => {
  await new Promise((r) => setImmediate(r))
}

test('terminal socket built from the webview host is mapped to the runtime', () => {
  const page = runBridge(RUNTIME)
  const W = page.ctx.window.WebSocket
  assert.equal(W.OPEN, 1)
  assert.equal(W.CONNECTING, 0)
  const s = new W('wss://webview.vscode-cdn.net/api/terminal?threadId=t')
  assert.equal(s.readyState, W.CONNECTING)
  assert.equal(s.OPEN, 1)
  const open = page.sent.find((m) => m.type === 'fb-ws-open')
  assert.ok(open)
  assert.equal(open.url, '/api/terminal?threadId=t')
})

test('webview asset URLs are still refused', () => {
  const page = runBridge(RUNTIME)
  const W = page.ctx.window.WebSocket
  let errored = false
  const s = new W('https://webview.vscode-cdn.net/assets/x.js')
  s.onerror = () => {
    errored = true
  }
  page.flush()
  assert.equal(errored, true)
  assert.equal(
    page.sent.filter((m) => m.type === 'fb-ws-open').length,
    0,
  )
})

test('uploads serialize FormData with a multipart boundary', async () => {
  const page = runBridge(RUNTIME)
  const fd = new FormData()
  fd.append('file', new Blob(['hello-upload']), 'a.png')
  const p = page.ctx.window.fetch('/api/upload', { method: 'POST', body: fd })
  p.then(
    () => {},
    () => {},
  )
  const msg = await waitFor(() => page.sent.find((m) => m.type === 'fb-http' && m.url === '/api/upload'), 'upload post')
  assert.ok(msg.bodyB64)
  assert.match(msg.headers['content-type'] || '', /^multipart\/form-data; boundary=/)
  const raw = Buffer.from(msg.bodyB64, 'base64').toString('utf8')
  assert.match(raw, /hello-upload/)
})

test('fetch resolves a real Response fed by streamed chunks', async () => {
  const page = runBridge(RUNTIME)
  const p = page.ctx.window.fetch('/api/stream')
  const msg = await waitFor(() => page.sent.find((m) => m.type === 'fb-http'), 'fetch post')
  page.deliver({ type: 'fb-http-result', id: msg.id, status: 200, statusText: 'OK', headers: { 'content-type': 'text/plain' } })
  const resp = await p
  assert.ok(resp instanceof Response)
  assert.equal(typeof resp.clone, 'function')
  assert.ok(resp.body instanceof ReadableStream)
  const textP = resp.body.pipeThrough(new TextDecoderStream()).getReader()
  page.deliver({ type: 'fb-http-chunk', id: msg.id, chunkB64: Buffer.from('hello ').toString('base64') })
  page.deliver({ type: 'fb-http-chunk', id: msg.id, chunkB64: Buffer.from('world').toString('base64') })
  page.deliver({ type: 'fb-http-chunk', id: msg.id, chunkB64: Buffer.from(' Tiếng Việt 中文 🎉', 'utf8').toString('base64') })
  page.deliver({ type: 'fb-http-done', id: msg.id })
  let out = ''
  for (;;) {
    const { done, value } = await textP.read()
    if (done) break
    out += value
  }
  assert.equal(out, 'hello world Tiếng Việt 中文 🎉')
})

test('React-style setAttribute src is bridged', async () => {
  const page = runBridge(RUNTIME)
  const img = new page.ctx.HTMLImageElement()
  img.setAttribute('src', '/api/ads/first-party/creative-image/7')
  const msg = await waitFor(
    () => page.sent.find((m) => m.type === 'fb-http' && m.url === '/api/ads/first-party/creative-image/7'),
    'img bridge post',
  )
  assert.ok(msg)
})

test('page loads mint unique request ids', async () => {
  const a = runBridge(RUNTIME, 'page-a')
  const b = runBridge(RUNTIME, 'page-b')
  a.ctx.window.fetch('/api/a')
  b.ctx.window.fetch('/api/a')
  const ida = await waitFor(() => a.sent.find((m) => m.type === 'fb-http'), 'page a post')
  const idb = await waitFor(() => b.sent.find((m) => m.type === 'fb-http'), 'page b post')
  assert.notEqual(ida.id, idb.id)
})

test('a string-body POST is on its way before fetch returns', () => {
  // pagehide/beforeunload: the exit engagement must already be posted when
  // the page dies, so no promise boundary may sit in front of postMessage.
  const page = runBridge(RUNTIME)
  const p = page.ctx.window.fetch('/api/ad/engagement', {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: '{"exit":"window_close"}',
  })
  p.catch(() => {})
  const msg = page.sent.find((m) => m.type === 'fb-http')
  assert.ok(msg, 'fb-http was not posted synchronously')
  assert.equal(msg.method, 'POST')
  assert.equal(msg.url, '/api/ad/engagement')
  assert.equal(msg.body, '{"exit":"window_close"}')
})

function stubHttp(handler) {
  const server = http.createServer(handler)
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => resolve(server))
  })
}

async function waitFor(fn, label) {
  const end = Date.now() + 5000
  for (;;) {
    const v = fn()
    if (v) return v
    if (Date.now() > end) throw new Error('timed out waiting for ' + label)
    await new Promise((r) => setTimeout(r, 25))
  }
}

function pageWebview(origin, token = 'pg-1') {
  const got = []
  const webview = { postMessage: (m) => got.push(m) && undefined }
  ext.__test.beginPage(webview, token, origin)
  return { webview, got, token }
}

test('host streams response chunks in order', async () => {
  const server = await stubHttp((req, res) => {
    res.writeHead(200, { 'content-type': 'text/plain' })
    res.write('hello ')
    res.write('world')
    res.end()
  })
  try {
    vscodeConfig = { runtimeUrl: `http://127.0.0.1:${server.address().port}` }
    const page = pageWebview(vscodeConfig.runtimeUrl)
    ext.__test.handleBridgeMessage(page.webview, { page: page.token, type: 'fb-http', id: 't-1', url: '/api/stream', method: 'GET', headers: {} })
    const got = page.got
    await waitFor(() => got.some((m) => m.type === 'fb-http-done'), 'done')
    const kinds = got.map((m) => m.type)
    // Chunk boundaries are transport-dependent; order and content are what matter.
    assert.equal(kinds[0], 'fb-http-result')
    assert.equal(kinds[kinds.length - 1], 'fb-http-done')
    assert.ok(kinds.slice(1, -1).every((k) => k === 'fb-http-chunk' && kinds.length >= 3))
    assert.equal(got[0].status, 200)
    const body = Buffer.concat(got.filter((m) => m.type === 'fb-http-chunk').map((m) => Buffer.from(m.chunkB64, 'base64'))).toString('utf8')
    assert.equal(body, 'hello world')
  } finally {
    server.close()
  }
})

test('host forwards the serialized upload body intact', async () => {
  let received = null
  const server = await stubHttp((req, res) => {
    const parts = []
    req.on('data', (c) => parts.push(c))
    req.on('end', () => {
      received = { contentType: req.headers['content-type'], raw: Buffer.concat(parts).toString('utf8') }
      res.writeHead(200, { 'content-type': 'text/plain' })
      res.end('ok')
    })
  })
  try {
    vscodeConfig = { runtimeUrl: `http://127.0.0.1:${server.address().port}` }
    const page = runBridge(vscodeConfig.runtimeUrl, 'pg-upload')
    const fd = new FormData()
    fd.append('file', new Blob(['hello-upload']), 'a.png')
    const p = page.ctx.window.fetch('/api/upload', { method: 'POST', body: fd })
    const msg = await waitFor(() => page.sent.find((m) => m.type === 'fb-http' && m.url === '/api/upload'), 'upload post')
    assert.ok(msg.bodyB64)
    const host = pageWebview(vscodeConfig.runtimeUrl, 'pg-upload')
    ext.__test.handleBridgeMessage(host.webview, msg)
    const got = host.got
    const doneP = waitFor(() => got.some((m) => m.type === 'fb-http-done'), 'upload done')
    page.deliver({ type: 'fb-http-result', id: msg.id, status: 200, statusText: 'OK', headers: {} })
    page.deliver({ type: 'fb-http-done', id: msg.id })
    await p
    await doneP
    assert.ok(received)
    assert.match(received.contentType || '', /^multipart\/form-data; boundary=/)
    assert.match(received.raw, /hello-upload/)
  } finally {
    server.close()
  }
})

test('terminal text frames arrive as text', async () => {
  const WS = require('ws')
  const wss = new WS.WebSocketServer({ port: 0, host: '127.0.0.1' })
  await new Promise((r) => wss.on('listening', r))
  wss.on('connection', (x) => x.send('{"type":"exit"}'))
  try {
    vscodeConfig = { runtimeUrl: `http://127.0.0.1:${wss.address().port}` }
    const page = pageWebview(vscodeConfig.runtimeUrl, 'pg-ws')
    ext.__test.handleBridgeMessage(page.webview, { page: page.token, type: 'fb-ws-open', id: 'w-1', url: '/api/terminal?threadId=t' })
    const ev = await waitFor(() => page.got.find((m) => m.type === 'fb-ev-message'), 'ws message')
    assert.equal(ev.binary, false)
    assert.equal(ev.data, '{"type":"exit"}')
    ext.__test.closeWebviewConnections(page.webview)
  } finally {
    wss.close()
  }
})

test('switching runtime sends the old page exit write to the old runtime only', async () => {
  const makeStub = () =>
    new Promise((resolve) => {
      const hits = []
      const server = http.createServer((req, res) => {
        const parts = []
        req.on('data', (c) => parts.push(c))
        req.on('end', () => {
          hits.push(`${req.method} ${req.url}`)
          res.writeHead(200, { 'content-type': 'application/json' })
          res.end('{"ok":true}')
        })
      })
      server.listen(0, '127.0.0.1', () => resolve({ server, hits, base: `http://127.0.0.1:${server.address().port}` }))
    })
  const a = await makeStub()
  const b = await makeStub()
  try {
    vscodeConfig = { runtimeUrl: b.base }
    const page = pageWebview(a.base, 'page-a')
    // The user switches to B: the page built for A is superseded.
    ext.__test.beginPageTransition(page.webview)
    ext.__test.beginPage(page.webview, 'page-b', b.base)

    ext.__test.handleBridgeMessage(page.webview, {
      page: 'page-a',
      type: 'fb-http',
      id: 'page-a-exit',
      url: '/api/ad/engagement',
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: '{"exit":"window_close"}',
    })
    await waitFor(() => a.hits.length === 1, 'old runtime got the exit write')
    assert.deepEqual(a.hits, ['POST /api/ad/engagement'])
    assert.deepEqual(b.hits, [])
  } finally {
    a.server.close()
    b.server.close()
  }
})

test('a superseded page cannot open new streams or sockets', async () => {
  const makeStub = () =>
    new Promise((resolve) => {
      const hits = []
      const server = http.createServer((req, res) => {
        hits.push(`${req.method} ${req.url}`)
        res.writeHead(200, { 'content-type': 'text/event-stream' })
        res.end()
      })
      server.listen(0, '127.0.0.1', () => resolve({ server, hits, base: `http://127.0.0.1:${server.address().port}` }))
    })
  const a = await makeStub()
  const b = await makeStub()
  try {
    vscodeConfig = { runtimeUrl: b.base }
    const page = pageWebview(a.base, 'page-a')
    ext.__test.beginPageTransition(page.webview)
    ext.__test.beginPage(page.webview, 'page-b', b.base)
    ext.__test.handleBridgeMessage(page.webview, { page: 'page-a', type: 'fb-http', id: 'g-old', url: '/api/events', method: 'GET', headers: {} })
    ext.__test.handleBridgeMessage(page.webview, { page: 'page-a', type: 'fb-sse-open', id: 's-old', url: '/api/events' })
    ext.__test.handleBridgeMessage(page.webview, { page: 'page-a', type: 'fb-ws-open', id: 'w-old', url: '/api/terminal' })
    await new Promise((r) => setTimeout(r, 200))
    assert.deepEqual(a.hits, [])
    assert.deepEqual(b.hits, [])
  } finally {
    a.server.close()
    b.server.close()
  }
})

test('a page the host did not build is refused', async () => {
  const hits = []
  const server = await stubHttp((req, res) => {
    hits.push(`${req.method} ${req.url}`)
    res.writeHead(200)
    res.end('ok')
  })
  try {
    vscodeConfig = { runtimeUrl: `http://127.0.0.1:${server.address().port}` }
    const webview = { postMessage: () => Promise.resolve(true) }
    ext.__test.handleBridgeMessage(webview, { type: 'fb-http', id: 'x-1', url: '/api/anything', method: 'POST', body: 'x' })
    ext.__test.handleBridgeMessage(webview, { page: 'made-up', type: 'fb-http', id: 'x-2', url: '/api/anything', method: 'POST', body: 'x' })
    await new Promise((r) => setTimeout(r, 150))
    assert.deepEqual(hits, [])
  } finally {
    server.close()
  }
})

test('a page cannot address a runtime it was not built for', async () => {
  let hitOther = false
  const other = await stubHttp((req, res) => {
    hitOther = true
    res.writeHead(200)
    res.end('ok')
  })
  const own = await stubHttp((req, res) => {
    res.writeHead(200)
    res.end('ok')
  })
  try {
    vscodeConfig = { runtimeUrl: `http://127.0.0.1:${own.address().port}` }
    const page = pageWebview(vscodeConfig.runtimeUrl, 'page-own')
    ext.__test.handleBridgeMessage(page.webview, {
      page: 'page-own',
      type: 'fb-http',
      id: 'x-other',
      url: `http://127.0.0.1:${other.address().port}/api/anything`,
      method: 'GET',
      headers: {},
    })
    const err = await waitFor(() => page.got.find((m) => m.type === 'fb-http-error'), 'refusal')
    assert.match(err.message, /refused non-runtime address/)
    await new Promise((r) => setTimeout(r, 100))
    assert.equal(hitOther, false)
  } finally {
    other.close()
    own.close()
  }
})

test('the bridge stamps every message with its page token', () => {
  const page = runBridge(RUNTIME, 'token-123')
  page.ctx.window.fetch('/api/ping')
  assert.equal(page.sent[0].page, 'token-123')
})

test('switching runtime closes the old connections', async () => {
  const WS = require('ws')
  let closed = false
  const wss = new WS.WebSocketServer({ port: 0, host: '127.0.0.1' })
  await new Promise((r) => wss.on('listening', r))
  wss.on('connection', (x) => x.on('close', () => {
    closed = true
  }))
  try {
    vscodeConfig = { runtimeUrl: `http://127.0.0.1:${wss.address().port}` }
    const page = pageWebview(vscodeConfig.runtimeUrl, 'pg-switch')
    ext.__test.handleBridgeMessage(page.webview, { page: page.token, type: 'fb-ws-open', id: 'w-9', url: '/api/terminal' })
    await waitFor(() => page.got.some((m) => m.type === 'fb-ev-open'), 'ws open')
    ext.__test.closeWebviewConnections(page.webview)
    await waitFor(() => closed, 'ws closed')
    assert.equal(closed, true)
  } finally {
    wss.close()
  }
})
