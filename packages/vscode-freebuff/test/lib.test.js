'use strict'
const test = require('node:test')
const assert = require('node:assert/strict')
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
  parsePortRange,
  engineUrls,
  resolveCacheDir,
  escapeHtml,
  isAllowedExternalUrl,
  findAnchorTab,
  rewriteWorkspaceBootstrap,
  emptyWorkspaceBootstrap,
} = require('../src/lib')

const RUNTIME = 'http://127.0.0.1:4320'
const WEBVIEW = 'https://abc.vscode-cdn.net'

test('bridge accepts runtime-relative paths', () => {
  assert.equal(resolveRuntimeUrl('/api/threads', RUNTIME), '/api/threads')
  assert.equal(resolveRuntimeUrl('/api/threads?x=1', RUNTIME), '/api/threads?x=1')
  assert.equal(resolveRuntimeUrl('api/threads', RUNTIME), '/api/threads')
})

test('bridge accepts absolute URLs on the selected runtime', () => {
  assert.equal(resolveRuntimeUrl('http://127.0.0.1:4320/api/events', RUNTIME), '/api/events')
})

test('bridge refuses any other address', () => {
  for (const url of ['http://evil.example/x', 'https://127.0.0.1:4320/x', '//evil.example/x', 'http://127.0.0.1:9999/x']) {
    assert.throws(() => resolveRuntimeUrl(url, RUNTIME), /refused non-runtime address|bad address/, url)
  }
})

test('bridge maps the webview host back to the runtime for /api/ only', () => {
  assert.equal(resolveRuntimeUrl('https://abc.vscode-cdn.net/api/terminal?x=1', RUNTIME, WEBVIEW), '/api/terminal?x=1')
  assert.equal(resolveRuntimeUrl('wss://abc.vscode-cdn.net/api/terminal', RUNTIME, WEBVIEW), '/api/terminal')
  for (const url of ['https://abc.vscode-cdn.net/assets/x.js', 'https://abc.vscode-cdn.net/', 'https://evil.example/api/x']) {
    assert.throws(() => resolveRuntimeUrl(url, RUNTIME, WEBVIEW), /refused non-runtime address/, url)
  }
})

test('host guard refuses any other address', () => {
  for (const url of ['http://evil.example/x', 'https://127.0.0.1:4320/x', '//evil.example/x']) {
    assert.throws(() => resolveHostTarget(RUNTIME, url), /refused non-runtime address/, url)
  }
  assert.equal(resolveHostTarget(RUNTIME, '/api/threads'), 'http://127.0.0.1:4320/api/threads')
  assert.equal(resolveHostTarget(RUNTIME, 'http://127.0.0.1:4320/api/threads'), 'http://127.0.0.1:4320/api/threads')
})

test('finds the assets the entry HTML needs', () => {
  const html = '<script type="module" src="/assets/index-abc.js"></script><link href="/assets/index-abc.css"><link href="/">'
  assert.deepEqual(refsFromHtml(html), ['/assets/index-abc.js', '/assets/index-abc.css'])
})

test('finds font refs in a stylesheet', () => {
  const css = '@font-face{src:url(/fonts/dm-mono/DMMono-Regular.ttf)} .a{background:url("/wallpapers/desert.webp")} .b{background:url(data:image/png;base64,AA)}'
  assert.deepEqual(refsFromCss(css), ['/fonts/dm-mono/DMMono-Regular.ttf', '/wallpapers/desert.webp'])
})

test('finds on-demand chunks and absolute asset literals in a script', () => {
  const js = 'import("./abap-BdImnpbu.js");const a="/wallpapers/desert.webp";const b="/assets/chime-CMcx1zyv.mp3";const c="/api/threads"'
  assert.deepEqual(refsFromJs(js, '/assets/index-abc.js').sort(), ['/assets/abap-BdImnpbu.js', '/assets/chime-CMcx1zyv.mp3', '/wallpapers/desert.webp', '/wallpapers/thumbs/desert.webp'])
})

test('derives wallpaper thumbnails that the bundle builds at runtime', () => {
  const js = 'Ice={"/wallpapers/alpine-mist.webp":{name:"x"},"/wallpapers/desert.webp":{name:"y"}}'
  const refs = refsFromJs(js, '/assets/i.js').sort()
  assert.deepEqual(refs, ['/wallpapers/alpine-mist.webp', '/wallpapers/desert.webp', '/wallpapers/thumbs/alpine-mist.webp', '/wallpapers/thumbs/desert.webp'])
})

test('ignores interpolated asset paths from template literals', () => {
  assert.deepEqual(refsFromJs('x=`/wallpapers/${e}.webp`;y="/fonts/a.ttf"', '/assets/i.js').sort(), ['/fonts/a.ttf'])
})

test('rewrites only static asset paths to webview resource URLs', () => {
  const base = 'https://host/vscode-resource/global/freebuff-ui/serve'
  assert.equal(rewriteStaticPaths('x="/assets/a.js" y="/api/threads"', base), `x="${base}/assets/a.js" y="/api/threads"`)
  assert.equal(rewriteCssRefs('src:url(/fonts/a.ttf) b:url(/api/x)', base), `src:url(${base}/fonts/a.ttf) b:url(/api/x)`)
  assert.equal(rewriteHtml('<script src="/assets/a.js">', base), `<script src="${base}/assets/a.js">`)
})

test('content policy closes script traffic but lets ad images load like a browser', () => {
  const csp = buildCsp('https://host')
  const connect = csp.split('; ').find((p) => p.startsWith('connect-src'))
  const img = csp.split('; ').find((p) => p.startsWith('img-src'))
  assert.equal(connect, "connect-src 'none'")
  assert.match(img, /https:/)
  assert.match(csp, /media-src/)
})

test('version gate compares the served version exactly', () => {
  assert.equal(isSupportedVersion('0.0.188', '0.0.188'), true)
  assert.equal(isSupportedVersion('0.0.189', '0.0.188'), false)
  assert.equal(isSupportedVersion('', '0.0.188'), false)
  assert.equal(isSupportedVersion(null, '0.0.188'), false)
})

test('selector lists healthy runtimes only, primary first', () => {
  const probes = [
    { url: 'http://b:1', ok: true, version: '0.0.188' },
    { url: 'http://a:1', ok: false, version: null },
    { url: 'http://p:1', ok: true, version: '0.0.188' },
    { url: 'http://b:1', ok: true, version: '0.0.188' },
  ]
  assert.deepEqual(healthyRuntimes(probes, 'http://p:1').map((p) => p.url), ['http://p:1', 'http://b:1'])
})

test('engine port range parses a bounded loopback range', () => {
  assert.deepEqual(parsePortRange('4330-4339'), [4330, 4339])
  assert.deepEqual(parsePortRange(' 4330 - 4331 '), [4330, 4331])
  for (const raw of ['', '4330', '4339-4330', 'abc', '1-500', '0-10', '1-70000']) {
    assert.equal(parsePortRange(raw), null, raw)
  }
  assert.deepEqual(engineUrls(4330, 4331), ['http://127.0.0.1:4330', 'http://127.0.0.1:4331'])
  assert.deepEqual(engineUrls(9, 1), [])
})

test('cache dir prefers the setting and never hardcodes a host path', () => {
  assert.equal(resolveCacheDir('/mnt/workspace/cache/freebuff-ui', '/fallback'), '/mnt/workspace/cache/freebuff-ui')
  assert.equal(resolveCacheDir('  ', '/fallback'), '/fallback')
  assert.equal(resolveCacheDir('', '/fallback'), '/fallback')
})

test('sidebar escapes runtime URLs and titles', () => {
  assert.equal(escapeHtml('"><img src=x onerror=y>'), '&quot;&gt;&lt;img src=x onerror=y&gt;')
  assert.equal(escapeHtml('http://127.0.0.1:4320'), 'http://127.0.0.1:4320')
})

test('external open allows web schemes only', () => {
  assert.equal(isAllowedExternalUrl('https://freebuff.com/x'), true)
  assert.equal(isAllowedExternalUrl('http://example.com/'), true)
  assert.equal(isAllowedExternalUrl('mailto:a@b.c'), true)
  for (const raw of ['vscode://x', 'file:///etc/passwd', 'javascript:alert(1)', 'data:text/html,x', 'not a url']) {
    assert.equal(isAllowedExternalUrl(raw), false, raw)
  }
})

// 0.0.188 bootstrap tabs are `{id, projectPath, spaceId}`: `id` is the
// thread id. Drafts and `file:<threadId>:<path>` tabs are never anchors.
const TAB_A = '5cfa6975-cdbd-428d-910f-7f0b4e385024'
const TAB_B = '1bc49679-4177-40dc-a634-27223daea608'
const SPACE = 'space-1'

function bootstrapOf(tabs) {
  return {
    workspace: { tabs, activeId: tabs[0] && tabs[0].id, windows: [], spaces: [{ id: SPACE, projectPath: '/p', name: 'p', activeId: tabs[0] && tabs[0].id }], activeSpaceId: SPACE },
    prefs: { theme: 'dark' },
  }
}

test('anchor tab: a 0.0.188 chat tab is found by its id', () => {
  const boot = bootstrapOf([
    { draft: true, id: 'draft-1', projectPath: '/p', spaceId: SPACE },
    { id: 'file:' + TAB_A + ':' + TAB_A, projectPath: '/p', spaceId: SPACE, openerId: TAB_A, file: { threadId: TAB_A, path: TAB_A } },
    { id: TAB_A, projectPath: '/p', spaceId: SPACE },
  ])
  const anchor = findAnchorTab(boot)
  assert.equal(anchor && anchor.id, TAB_A)
  const out = rewriteWorkspaceBootstrap(boot)
  assert.equal(out.workspace.tabs.length, 1)
  assert.deepEqual(out.workspace.tabs[0], {
    id: 'file:' + TAB_A + ':' + TAB_A,
    projectPath: '/p',
    spaceId: SPACE,
    openerId: TAB_A,
    file: { threadId: TAB_A, path: TAB_A },
  })
  assert.equal(out.workspace.activeId, out.workspace.tabs[0].id)
  assert.equal(out.workspace.activeSpaceId, SPACE)
  assert.deepEqual(out.workspace.windows, [])
})

test('anchor tab: a root thread wins over a tab opened from another thread', () => {
  const boot = bootstrapOf([
    { id: TAB_A, projectPath: '/p', spaceId: SPACE, openerId: TAB_B },
    { id: TAB_B, projectPath: '/p', spaceId: SPACE },
  ])
  assert.equal(findAnchorTab(boot).id, TAB_B)
})

test('anchor tab: a child tab is used when it is the only chat tab', () => {
  const boot = bootstrapOf([{ id: TAB_A, projectPath: '/p', spaceId: SPACE, openerId: TAB_B }])
  assert.equal(findAnchorTab(boot).id, TAB_A)
})

test('anchor tab: legacy threadId and thread.id shapes still work', () => {
  assert.equal(findAnchorTab(bootstrapOf([{ id: 'x', threadId: TAB_A, projectPath: '/p', spaceId: SPACE }])).threadId, TAB_A)
  assert.equal(findAnchorTab(bootstrapOf([{ id: 'x', thread: { id: TAB_A }, projectPath: '/p', spaceId: SPACE }])).thread.id, TAB_A)
})

test('anchor tab: drafts, file tabs and an empty workspace have no anchor', () => {
  const empty = rewriteWorkspaceBootstrap(bootstrapOf([]))
  assert.equal(empty, null)
  assert.equal(findAnchorTab(bootstrapOf([{ draft: true, id: TAB_A, projectPath: '/p', spaceId: SPACE }])), null)
  assert.equal(findAnchorTab(bootstrapOf([{ id: 'file:' + TAB_A + ':x', projectPath: '/p', spaceId: SPACE, file: { threadId: TAB_A, path: 'x' } }])), null)
  assert.equal(findAnchorTab({ workspace: { tabs: 'nope' } }), null)
})

test('empty workspace bootstrap keeps prefs but depletes tabs and spaces', () => {
  const boot = bootstrapOf([
    { id: TAB_A, projectPath: '/p', spaceId: SPACE },
    { id: TAB_B, projectPath: '/p', spaceId: SPACE },
  ])
  boot.prefs = { theme: 'light' }
  const out = emptyWorkspaceBootstrap(boot)
  assert.deepEqual(out.workspace.tabs, [])
  assert.equal(out.workspace.activeId, null)
  assert.equal(out.workspace.activeSpaceId, null)
  assert.deepEqual(out.workspace.windows, [])
  assert.deepEqual(out.workspace.spaces, [])
  assert.equal(out.prefs.theme, 'light')
  // The source bootstrap is untouched.
  assert.equal(boot.workspace.tabs.length, 2)
})
