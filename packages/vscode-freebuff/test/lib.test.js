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
} = require('../src/lib')

const RUNTIME = 'http://127.0.0.1:4320'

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
  assert.deepEqual(refsFromJs(js, '/assets/index-abc.js').sort(), ['/assets/abap-BdImnpbu.js', '/assets/chime-CMcx1zyv.mp3', '/wallpapers/desert.webp'])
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
