'use strict'
// Editor-tab lifecycle against a vscode stub that behaves like the real API:
// `panel.webview` throws once the panel is disposed, and posting to a
// disposed webview rejects. Covers the close/reopen path and what a tab
// close may and may not abort.
const test = require('node:test')
const assert = require('node:assert/strict')
const http = require('node:http')
const os = require('node:os')
const path = require('node:path')
const Module = require('node:module')
const vm = require('node:vm')

const panels = []
const commands = new Map()
let vscodeConfig = {}

function createPanelStub() {
  const disposeFns = []
  const messageFns = []
  let disposed = false
  const webview = {
    options: {},
    html: '',
    cspSource: 'https://webview.local',
    sent: [],
    asWebviewUri: (uri) => ({ toString: () => 'https://webview.local' + uri.fsPath }),
    onDidReceiveMessage(fn) {
      messageFns.push(fn)
    },
    postMessage(m) {
      this.sent.push(m)
      return disposed ? Promise.reject(new Error('Webview is disposed')) : Promise.resolve(true)
    },
    receive(m) {
      for (const fn of messageFns) fn(m)
    },
  }
  const panel = {
    reveal() {},
    onDidDispose(fn) {
      disposeFns.push(fn)
    },
    dispose() {
      if (disposed) return
      disposed = true
      for (const fn of disposeFns) fn()
    },
    get webview() {
      if (disposed) throw new Error('Webview is disposed')
      return webview
    },
  }
  panels.push(panel)
  return panel
}

const vscodeStub = {
  workspace: { getConfiguration: () => ({ get: (k) => vscodeConfig[k], update: async () => {} }) },
  window: {
    createWebviewPanel: () => createPanelStub(),
    registerWebviewViewProvider: () => ({ dispose() {} }),
    showWarningMessage: async () => undefined,
    showQuickPick: async () => undefined,
  },
  commands: {
    registerCommand: (id, fn) => {
      commands.set(id, fn)
      return { dispose() {} }
    },
  },
  env: { openExternal() {} },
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

function startRuntime() {
  const state = { sseOpen: 0, sseClosed: 0, posts: [], abortedPosts: 0 }
  const server = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://x/')
    if (u.pathname === '/__freebuff/health') {
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true }))
      return
    }
    if (u.pathname === '/') {
      // An unsupported title keeps buildHtml away from mirroring.
      res.writeHead(200, { 'content-type': 'text/html' })
      res.end('<html><head><title>0.0.999</title></head><body></body></html>')
      return
    }
    if (u.pathname === '/api/events') {
      state.sseOpen++
      res.writeHead(200, { 'content-type': 'text/event-stream' })
      res.write('event: hello\ndata: {}\n\n')
      req.on('close', () => {
        state.sseClosed++
      })
      return
    }
    const parts = []
    req.on('data', (c) => parts.push(c))
    req.on('end', () => {
      const entry = { method: req.method, url: u.pathname, body: Buffer.concat(parts).toString('utf8'), finished: false }
      state.posts.push(entry)
      // Hold the response: the page is gone by the time it is written.
      setTimeout(() => {
        entry.finished = true
        res.writeHead(200, { 'content-type': 'application/json' })
        res.end('{"ok":true}')
      }, 250)
      res.on('close', () => {
        if (!entry.finished) state.abortedPosts++
      })
    })
  })
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      const base = `http://127.0.0.1:${server.address().port}`
      vscodeConfig = { runtimeUrl: base }
      resolve({ server, state, base })
    })
  })
}

async function waitFor(fn, label) {
  const end = Date.now() + 5000
  for (;;) {
    const v = await fn()
    if (v) return v
    if (Date.now() > end) throw new Error('timed out waiting for ' + label)
    await new Promise((r) => setTimeout(r, 20))
  }
}

async function activateExtension() {
  // Tab state lives in the module: close whatever an earlier test left open.
  for (const panel of panels) {
    try {
      panel.dispose()
    } catch (e) {}
  }
  panels.length = 0
  commands.clear()
  ext.activate({ subscriptions: [], globalStorageUri: { fsPath: path.join(os.tmpdir(), 'freebuff-panel-test') } })
}

test('closing the tab cleans up without reading the disposed webview', async () => {
  const { server, state } = await startRuntime()
  try {
    await activateExtension()
    const open = commands.get('freebuff.open')
    assert.equal(typeof open, 'function')
    open({})
    await waitFor(() => panels.length === 1, 'first panel')
    const first = panels[0]

    ext.__test.beginPage(first.webview, 'pg-close', vscodeConfig.runtimeUrl)
    ext.__test.handleBridgeMessage(first.webview, { page: 'pg-close', type: 'fb-sse-open', id: 's-close', url: '/api/events' })
    await waitFor(() => state.sseOpen === 1, 'sse open')

    // A real panel's webview getter throws here; cleanup must still happen.
    assert.doesNotThrow(() => first.dispose())
    await waitFor(() => state.sseClosed === 1, 'sse closed by dispose')

    // Reopening must build a fresh tab instead of reusing the disposed one.
    open({})
    await waitFor(() => panels.length === 2, 'second panel after reopen')
    await waitFor(() => panels[1].webview.html.includes('Unsupported Freebuff version'), 'rebuilt page')
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('reload rebuilds the document even when the page is unchanged', async () => {
  const { server } = await startRuntime()
  try {
    await activateExtension()
    commands.get('freebuff.open')({})
    await waitFor(() => panels.length === 1, 'panel')
    await waitFor(() => panels[0].webview.html.includes('Unsupported Freebuff version'), 'first page')
    const first = panels[0].webview.html
    commands.get('freebuff.reload')({})
    await waitFor(() => panels[0].webview.html !== first, 'rebuilt page')
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('a POST already on its way survives the tab close', async () => {
  const { server, state } = await startRuntime()
  try {
    await activateExtension()
    commands.get('freebuff.open')({})
    await waitFor(() => panels.length === 1, 'panel')
    const panel = panels[0]
    ext.__test.beginPage(panel.webview, 'pg-post', vscodeConfig.runtimeUrl)
    ext.__test.handleBridgeMessage(panel.webview, {
      page: 'pg-post',
      type: 'fb-http',
      id: 'p-exit',
      url: '/api/ad/engagement',
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: '{"exit":"window_close"}',
    })
    await waitFor(() => state.posts.length === 1, 'post received')
    // The page is gone before the runtime answers.
    panel.dispose()
    await waitFor(() => state.posts[0].finished, 'post completed after dispose')
    assert.equal(state.abortedPosts, 0)
    assert.equal(state.posts[0].body, '{"exit":"window_close"}')
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('a GET response stream is aborted when its tab closes', async () => {
  const { server, state } = await startRuntime()
  try {
    await activateExtension()
    commands.get('freebuff.open')({})
    await waitFor(() => panels.length === 1, 'panel')
    const panel = panels[0]
    ext.__test.beginPage(panel.webview, 'pg-get', vscodeConfig.runtimeUrl)
    ext.__test.handleBridgeMessage(panel.webview, { page: 'pg-get', type: 'fb-http', id: 'g-1', url: '/api/events', method: 'GET', headers: {} })
    await waitFor(() => state.sseClosed === 0 && state.posts.length === 0 && state.sseOpen === 1, 'get open')
    panel.dispose()
    await waitFor(() => state.sseClosed === 1, 'get aborted')
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

function openTestTab() {
  commands.get('freebuff.open')({})
  return waitFor(() => panels.length === 1 && panels[0], 'panel')
}

function testContext() {
  return { subscriptions: [], globalStorageUri: { fsPath: path.join(os.tmpdir(), 'freebuff-panel-test') } }
}

test('ready page: press and open deliver immediately and never replay', async () => {
  const { server } = await startRuntime()
  try {
    await activateExtension()
    const panel = await openTestTab()
    const webview = panel.webview
    ext.__test.beginPage(webview, 'pg-ready', vscodeConfig.runtimeUrl)
    webview.receive({ page: 'pg-ready', type: 'fb-page-ready' })
    ext.__test.openThreadInTab(testContext(), 'thread-1', '/scratch/demo')
    ext.__test.pressMenuInTab(testContext(), 'button.shell-nav-button[aria-label="Settings"]')
    const direct = () => webview.sent.filter((m) => m.type === 'fb-open-thread' || m.type === 'fb-press')
    assert.equal(direct().length, 2)
    // A later reload re-announces readiness: nothing must replay.
    commands.get('freebuff.reload')({})
    ext.__test.beginPage(webview, 'pg-reload', vscodeConfig.runtimeUrl)
    webview.receive({ page: 'pg-reload', type: 'fb-page-ready' })
    assert.equal(direct().length, 2)
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('loading page: press and open queue exactly one delivery', async () => {
  const { server } = await startRuntime()
  try {
    await activateExtension()
    const panel = await openTestTab()
    const webview = panel.webview
    commands.get('freebuff.reload')({})
    ext.__test.beginPage(webview, 'pg-loading', vscodeConfig.runtimeUrl)
    ext.__test.openThreadInTab(testContext(), 'thread-1', '/scratch/demo')
    ext.__test.pressMenuInTab(testContext(), 'button.shell-nav-button[aria-label="Settings"]')
    const delivered = () => webview.sent.filter((m) => m.type === 'fb-open-thread' || m.type === 'fb-press')
    assert.equal(delivered().length, 0)
    webview.receive({ page: 'pg-loading', type: 'fb-page-ready' })
    assert.equal(delivered().length, 2)
    webview.receive({ page: 'pg-loading', type: 'fb-page-ready' })
    assert.equal(delivered().length, 2)
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('rail destination: ready page receives it immediately and only once', async () => {
  const { server } = await startRuntime()
  try {
    await activateExtension()
    const panel = await openTestTab()
    const webview = panel.webview
    ext.__test.beginPage(webview, 'pg-nav-ready', vscodeConfig.runtimeUrl)
    webview.receive({ page: 'pg-nav-ready', type: 'fb-page-ready' })
    ext.__test.pressNavInTab(testContext(), 'Sites')
    const navs = () => webview.sent.filter((m) => m.type === 'fb-nav')
    assert.deepEqual(navs(), [{ type: 'fb-nav', label: 'Sites' }])
    // A reload re-announces readiness: the destination must not replay.
    ext.__test.beginPage(webview, 'pg-nav-reload', vscodeConfig.runtimeUrl)
    webview.receive({ page: 'pg-nav-reload', type: 'fb-page-ready' })
    assert.equal(navs().length, 1)
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('rail destination: a loading page is handed the queued one on ready', async () => {
  const { server } = await startRuntime()
  try {
    await activateExtension()
    const panel = await openTestTab()
    const webview = panel.webview
    commands.get('freebuff.reload')({})
    ext.__test.beginPage(webview, 'pg-nav-loading', vscodeConfig.runtimeUrl)
    ext.__test.pressNavInTab(testContext(), 'Settings')
    assert.equal(webview.sent.filter((m) => m.type === 'fb-nav').length, 0)
    webview.receive({ page: 'pg-nav-loading', type: 'fb-page-ready' })
    assert.deepEqual(webview.sent.filter((m) => m.type === 'fb-nav'), [{ type: 'fb-nav', label: 'Settings' }])
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('rail destination: only a plain rail label may become a selector', () => {
  assert.equal(ext.__test.navSelector('Home'), 'button.shell-nav-button[aria-label="Home"]')
  assert.equal(ext.__test.navSelector('Join our Discord'), 'button.shell-nav-button[aria-label="Join our Discord"]')
  for (const bad of ['', ' Site', 'x"] , body {display:none} ["', 'a b', null, 42, 'x'.repeat(41)]) {
    assert.equal(ext.__test.navSelector(bad), null, 'refused ' + String(bad))
  }
})

test('runtime switch clears queued thread-open and press', async () => {
  const { server } = await startRuntime()
  try {
    await activateExtension()
    const panel = await openTestTab()
    const webview = panel.webview
    commands.get('freebuff.reload')({})
    ext.__test.beginPage(webview, 'pg-old', vscodeConfig.runtimeUrl)
    ext.__test.openThreadInTab(testContext(), 'thread-1', '/scratch/demo')
    ext.__test.pressMenuInTab(testContext(), 'button.shell-nav-button[aria-label="Settings"]')
    // A thread id from runtime A must never be applied after switching.
    await ext.__test.switchRuntime(testContext(), vscodeConfig.runtimeUrl)
    ext.__test.beginPage(webview, 'pg-new', vscodeConfig.runtimeUrl)
    const before = webview.sent.length
    webview.receive({ page: 'pg-new', type: 'fb-page-ready' })
    assert.equal(webview.sent.length, before)
    assert.equal(webview.sent.filter((m) => m.type === 'fb-open-thread' || m.type === 'fb-press').length, 0)
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('tab layout css removes the frame chrome and hides no ad', () => {
  const css = ext.__test.TAB_CSS
  assert.match(css, /\.workspace-frame\s*\{/)
  assert.match(css, /margin-left: 0 !important/)
  assert.match(css, /margin-right: 0 !important/)
  assert.match(css, /margin-bottom: 0 !important/)
  assert.match(css, /\.workspace-frame-edge \{ display: none !important; \}/)
  // The icon rail duplicates the side bar header, so the tab hides it.
  assert.match(css, /\.shell-navigation \{ display: none !important; \}/)
  assert.doesNotMatch(css, /ad-|ads?[-_]|sidebar-ad|sponsor/i)
})

// Runs the injected tab script against a tiny fake DOM. `tick()` calls the
// pending 500 ms interval callback once; the script clears the interval when
// it is done, so a cleared timer is the observable "stopped" signal.
function runTabScript({ collapsed = false, buttonAfter = 0, clickCollapses = true } = {}) {
  const state = { collapsed, clicks: 0, ticks: 0 }
  const button = {
    click: () => {
      state.clicks += 1
      if (clickCollapses) state.collapsed = true
    },
  }
  const aside = {
    getAttribute: (name) => (name === 'data-collapsed' ? String(state.collapsed) : null),
    hasAttribute: (name) => name === 'inert' && state.collapsed,
  }
  const document = {
    querySelector(selector) {
      if (selector === '.project-sidebar') return aside
      if (selector === '.shell-sidebar-toggle[aria-label="Collapse left sidebar"]') {
        return state.ticks >= buttonAfter ? button : null
      }
      return null
    },
  }
  const timers = []
  const ctx = {
    document,
    window: { addEventListener: () => {} },
    setInterval: (fn) => { timers.push(fn); return timers.length },
    clearInterval: (id) => { timers[id - 1] = null },
  }
  vm.createContext(ctx)
  const code = ext.__test.TAB_SCRIPT.replace(/^<script>\s*/, '').replace(/\s*<\/script>$/, '')
  vm.runInContext(code, ctx)
  return {
    state,
    pending: () => timers.some(Boolean),
    tick(n = 1) {
      for (let i = 0; i < n; i++) {
        const fn = timers[0]
        if (!fn) return
        state.ticks += 1
        fn()
      }
    },
  }
}

test('tab script collapses the menu once and does not fight a reopen', () => {
  const run = runTabScript()
  run.tick()
  assert.equal(run.state.clicks, 1)
  assert.equal(run.state.collapsed, true)
  assert.equal(run.pending(), false, 'the interval is cleared after the first collapse')
  run.state.collapsed = false // the person reopens the menu
  run.tick(5)
  assert.equal(run.state.clicks, 1, 'no second click after a reopen')
})

test('tab script leaves an already collapsed menu alone', () => {
  const run = runTabScript({ collapsed: true })
  run.tick()
  assert.equal(run.state.clicks, 0)
  assert.equal(run.pending(), false)
})

test('tab script retries until the toggle exists, then stops', () => {
  const run = runTabScript({ buttonAfter: 2 })
  run.tick(1)
  assert.equal(run.state.clicks, 0)
  run.tick(1)
  assert.equal(run.state.clicks, 1)
  assert.equal(run.pending(), false)
})

test('tab script gives up after the retry budget', () => {
  const run = runTabScript({ clickCollapses: false })
  run.tick(45)
  // The loop clears itself at tries > 40, so the 41st tick is the last click.
  assert.equal(run.state.clicks, 41)
  assert.equal(run.pending(), false)
})


test('tab dispose clears queued thread-open and press', async () => {
  const { server } = await startRuntime()
  try {
    await activateExtension()
    const panel = await openTestTab()
    commands.get('freebuff.reload')({})
    ext.__test.beginPage(panel.webview, 'pg-gone', vscodeConfig.runtimeUrl)
    ext.__test.openThreadInTab(testContext(), 'thread-1', '/scratch/demo')
    panel.dispose()
    commands.get('freebuff.open')({})
    const reopened = await waitFor(() => panels.length === 2 && panels[1], 'reopened panel')
    ext.__test.beginPage(reopened.webview, 'pg-fresh', vscodeConfig.runtimeUrl)
    reopened.webview.receive({ page: 'pg-fresh', type: 'fb-page-ready' })
    assert.equal(reopened.webview.sent.filter((m) => m.type === 'fb-open-thread' || m.type === 'fb-press').length, 0)
  } finally {
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

function fakeSidebarWebview() {
  return {
    sent: [],
    postMessage(m) {
      this.sent.push(m)
      return Promise.resolve(true)
    },
  }
}

test('sidebar rename, archive and pin POSTs pass through to the runtime', async () => {
  const { server, state } = await startRuntime()
  const webview = fakeSidebarWebview()
  try {
    await activateExtension()
    ext.__test.trackSidebarWebview(webview, true)
    ext.__test.beginPage(webview, 'pg-sb', vscodeConfig.runtimeUrl)
    for (const [id, url, body] of [
      ['r-rename', '/api/thread/abc/rename', '{"title":"New name"}'],
      ['r-archive', '/api/thread/abc/archive', '{"archived":true}'],
      ['r-pin', '/api/settings/ui', '{"pinnedThreads":{"abc":{}}}'],
    ]) {
      ext.__test.handleBridgeMessage(webview, { page: 'pg-sb', type: 'fb-http', id, url, method: 'POST', headers: { 'content-type': 'application/json' }, body })
    }
    await waitFor(() => state.posts.length === 3, 'all three posts forwarded')
    assert.deepEqual(state.posts.map((p) => p.url).sort(), ['/api/settings/ui', '/api/thread/abc/archive', '/api/thread/abc/rename'])
    assert.ok(!webview.sent.some((m) => m.status === 204), 'nothing swallowed')
  } finally {
    ext.__test.trackSidebarWebview(webview, false)
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('sidebar workspace, attention and creation POSTs are denied with 204', async () => {
  const { server, state } = await startRuntime()
  const webview = fakeSidebarWebview()
  try {
    await activateExtension()
    ext.__test.trackSidebarWebview(webview, true)
    ext.__test.beginPage(webview, 'pg-sb', vscodeConfig.runtimeUrl)
    for (const [id, url] of [
      ['d-workspace', '/api/workspace'],
      ['d-attention', '/api/attention'],
      ['d-threads', '/api/threads'],
      ['d-projects', '/api/projects'],
      ['d-cloud-projects', '/api/cloud/projects'],
      ['d-thread-scratch', '/api/thread-scratch'],
      ['d-abs-workspace', vscodeConfig.runtimeUrl + '/api/workspace?x=1'],
    ]) {
      ext.__test.handleBridgeMessage(webview, { page: 'pg-sb', type: 'fb-http', id, url, method: 'POST', headers: {}, body: '{}' })
    }
    assert.equal(webview.sent.filter((m) => m.status === 204).length, 7)
    await new Promise((r) => setTimeout(r, 300))
    assert.equal(state.posts.length, 0)
  } finally {
    ext.__test.trackSidebarWebview(webview, false)
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})

test('sidebar bootstrap without an anchor serves a synthetic empty workspace', async () => {
  const { server } = await startRuntime()
  const webview = fakeSidebarWebview()
  try {
    await activateExtension()
    ext.__test.trackSidebarWebview(webview, true)
    ext.__test.beginPage(webview, 'pg-sb', vscodeConfig.runtimeUrl)
    // The test stub answers every /api/** with {ok:true}: no anchor tab, so
    // the rewrite returns null and the host must not serve it unrewritten.
    ext.__test.handleBridgeMessage(webview, { page: 'pg-sb', type: 'fb-http', id: 'b-1', url: '/api/workspace/bootstrap', method: 'GET', headers: {} })
    await waitFor(() => webview.sent.some((m) => m.type === 'fb-http-done'), 'bootstrap done')
    const raw = Buffer.concat(webview.sent.filter((m) => m.type === 'fb-http-chunk').map((m) => Buffer.from(m.chunkB64, 'base64'))).toString('utf8')
    const body = JSON.parse(raw)
    const ws = body.workspace || body
    assert.deepEqual(ws.tabs, [])
    assert.equal(ws.activeId, null)
  } finally {
    ext.__test.trackSidebarWebview(webview, false)
    ext.__test.closeWebviewConnections()
    server.closeAllConnections()
    server.close()
  }
})
