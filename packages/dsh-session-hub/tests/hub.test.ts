// @vitest-environment node
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import type { IncomingMessage, ServerResponse } from 'node:http'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apply, resolveConfig, type HubContext } from '../src/index.js'
import { HubService } from '../src/hub.js'
import { CursorStore } from '../src/cursors.js'
import { authorize, readJsonBody } from '../src/http.js'
import { HubError, parseIngestBody } from '../src/types.js'

let dir: string

interface FakeEvent { type: string; seq: number; time: number; data: unknown }

function makeServices() {
  const log: FakeEvent[] = []
  const appended: Array<[string, unknown]> = []
  const flushes: string[] = []
  const session = {
    append: (type: string, data: unknown) => {
      appended.push([type, data])
      const event = { type, seq: log.length, time: 1000 + log.length, data }
      log.push(event)
      return event
    },
  }
  const sessions = {
    get: vi.fn(() => undefined),
    prepare: vi.fn(() => session),
    enter: vi.fn(() => vi.fn()),
    announce: vi.fn(),
    flush: vi.fn(async () => { flushes.push('flush'); return true }),
  }
  const data = {
    flush: vi.fn(async () => {}),
    close: vi.fn(async () => {}),
    open: vi.fn(async (id: string, opts: { mode: string }) => {
      if (opts.mode === 'read') {
        if (id === 'missing') throw new Error('not found')
        return { readEvents: async (from = 0, to = log.length) => log.slice(from, to) }
      }
      return data
    }),
    create: vi.fn(async () => data),
    readonlyView: vi.fn(() => ({ readEvents: async () => log })),
    readEvents: async (from = 0, to = log.length) => log.slice(from, to),
  }
  return { log, appended, flushes, session, sessions, data }
}

function makeCtx(services: ReturnType<typeof makeServices>) {
  const routes = new Map<string, (req: IncomingMessage, res: ServerResponse) => void | Promise<void>>()
  let disposer: (() => void) | undefined
  const ctx = {
    get: (name: string) => (name === 'sessions' ? services.sessions : name === 'sessionData' ? services.data : undefined),
    effect: (factory: () => () => void) => { disposer = factory(); return () => disposer?.() },
    webServer: {
      register: (route: { path: string; handler: (req: IncomingMessage, res: ServerResponse) => void | Promise<void> }) => {
        routes.set(route.path, route.handler)
        return () => routes.delete(route.path)
      },
    },
  } as unknown as HubContext & { routes: typeof routes; dispose: () => void }
  return { ctx, routes, dispose: () => disposer?.() }
}

function fakeRes() {
  const res = {
    statusCode: 200,
    headers: {} as Record<string, string>,
    body: '',
    setHeader: vi.fn((key: string, value: string) => { res.headers[key] = value }),
    end: vi.fn((chunk?: string) => { res.body = chunk ?? '' }),
  }
  return res as unknown as ServerResponse & { body: string; statusCode: number }
}

function fakeReq(url: string, method = 'GET', token?: string, body?: unknown): IncomingMessage {
  const iterable = body === undefined ? [] : [Buffer.from(JSON.stringify(body))]
  return {
    url,
    method,
    headers: token === undefined ? {} : { authorization: `Bearer ${token}` },
    async *[Symbol.asyncIterator]() { for (const chunk of iterable) yield chunk },
  } as unknown as IncomingMessage
}

beforeEach(async () => { dir = await mkdtemp(join(tmpdir(), 'hub-')) })
afterEach(async () => {
  // Cursor writes are fire-and-forget; let them settle before removing the
  // fixture so a late rename cannot recreate the directory mid-cleanup.
  await new Promise(resolve => setTimeout(resolve, 50))
  await rm(dir, { recursive: true, force: true })
})

describe('session hub (M-966)', () => {
  it('resolves config from env when the row is empty', () => {
    const config = resolveConfig({}, { MULTICA_DSH_HUB_TOKEN: 'tok', HOME: dir })
    expect(config.token).toBe('tok')
    expect(config.cursorPath).toContain('.dsh/.segments/session-hub-cursors.json')
    expect(config.maxBodyBytes).toBe(32 * 1024 * 1024)
  })

  it('requires a configured bearer token, then a matching one', () => {
    expect(() => authorize(fakeReq('/', 'GET', 'tok'), '')).toThrow(HubError)
    try { authorize(fakeReq('/', 'GET', 'tok'), 'tok') } catch (error) {
      expect((error as HubError).status).toBe(503)
    }
    expect(() => authorize(fakeReq('/', 'GET', 'bad'), 'tok')).toThrow(/invalid bearer/)
    expect(() => authorize(fakeReq('/', 'GET'), 'tok')).toThrow(/bearer token required/)
    expect(() => authorize(fakeReq('/', 'GET', 'tok'), 'tok')).not.toThrow()
  })

  it('validates ingest bodies', () => {
    expect(() => parseIngestBody({})).toThrow(/events/)
    expect(() => parseIngestBody({ events: [{ type: 'x' }] })).toThrow(/seq/)
    expect(parseIngestBody({ cwd: '/w', events: [{ type: 'assistant/message', seq: 1, data: {} }] })).toEqual({
      cwd: '/w', events: [{ type: 'assistant/message', seq: 1, data: {} }],
    })
  })

  it('dedupes by remote seq across reconnects and reloads the cursor', async () => {
    const services = makeServices()
    const cursorPath = join(dir, 'cursors.json')
    const cursors = new CursorStore(cursorPath)
    await cursors.load()
    const hub = new HubService(makeCtx(services).ctx, cursors)
    const body = { events: [
      { type: 'assistant/message', seq: 1, data: { n: 1 } },
      { type: 'tool/call', seq: 2, data: { n: 2 } },
    ] }
    const first = await hub.ingest('sess-1', body)
    expect(first.accepted).toBe(2)
    expect(services.appended).toHaveLength(2)
    const replay = await hub.ingest('sess-1', body)
    expect(replay.accepted).toBe(0)
    expect(services.appended).toHaveLength(2) // no duplicate appends
    expect(services.flushes).toHaveLength(1)

    // A new hub process (new service, same cursor file) still drops the replay.
    await new Promise(resolve => setTimeout(resolve, 50))
    const reloaded = new CursorStore(cursorPath)
    await reloaded.load()
    const hub2 = new HubService(makeCtx(makeServices()).ctx, reloaded)
    expect((await hub2.ingest('sess-1', body)).accepted).toBe(0)
    expect(JSON.parse(await readFile(cursorPath, 'utf8'))['sess-1'].seq).toBe(2)
  })

  it('appends message events with their surface fields', async () => {
    const services = makeServices()
    const append = vi.spyOn(services.session, 'append')
    const cursors = new CursorStore(join(dir, 'cursors.json'))
    await cursors.load()
    const hub = new HubService(makeCtx(services).ctx, cursors)
    await hub.ingest('sess-1', parseIngestBody({ events: [
      { type: 'system/message', seq: 0, data: { n: 0 }, surfaceOp: 'append' },
      { type: 'tool/result', seq: 1, data: { n: 1 }, surfaceOp: 'append', sourceEventSeqs: [0] },
      { type: 'turn/start', seq: 2, data: { n: 2 } },
    ] }))
    expect(append.mock.calls as unknown[][]).toEqual([
      ['system/message', { n: 0 }, { surfaceOp: 'append' }],
      ['tool/result', { n: 1 }, { surfaceOp: 'append', sourceEventSeqs: [0] }],
      ['turn/start', { n: 2 }],
    ])
  })

  it('creates an unknown session without a restore marker', async () => {
    const services = makeServices()
    services.data.open.mockRejectedValueOnce(new Error('not found'))
    const cursors = new CursorStore(join(dir, 'cursors.json'))
    await cursors.load()
    await new HubService(makeCtx(services).ctx, cursors).ingest('sess-1', { events: [{ type: 'turn/start', seq: 0, data: {} }] })
    expect(services.sessions.prepare as unknown as ReturnType<typeof vi.fn>).toHaveBeenCalledWith(services.data, { mode: 'create' })
    expect(services.data.flush).not.toHaveBeenCalled()
  })

  it('stores the restore marker and shifts later seq references past it', async () => {
    const services = makeServices()
    const append = vi.spyOn(services.session, 'append')
    const path = join(dir, 'cursors.json')
    const cursors = new CursorStore(path)
    await cursors.load()
    const event = (seq: number) => ({ type: 'user/message', seq, data: {}, surfaceOp: 'append' as const })
    await new HubService(makeCtx(services).ctx, cursors).ingest('sess-1', { events: [event(0), event(1)] })

    // Hub restart: restoring adds one local-only marker at seq 2.
    services.log.push({ type: 'session/end-seed', seq: 2, time: 0, data: {} })
    const hub = new HubService(makeCtx(services).ctx, cursors)
    await hub.ingest('sess-1', { events: [
      event(2),
      { ...event(3), surfaceOp: { op: 'replace', startSeq: 1, endSeq: 2 }, sourceEventSeqs: [1, 2] },
    ] })
    expect(services.data.flush).toHaveBeenCalled()
    expect((append.mock.calls as unknown[][]).at(-1)![2]).toEqual({
      surfaceOp: { op: 'replace', startSeq: 1, endSeq: 3 },
      sourceEventSeqs: [1, 3],
    })
    await new Promise(resolve => setTimeout(resolve, 50))
    const reloaded = new CursorStore(path)
    await reloaded.load()
    expect(reloaded.local('sess-1', 3)).toBe(4)
  })

  it('writes a turn cut off by a restart to storage until it ends', async () => {
    const services = makeServices()
    const path = join(dir, 'cursors.json')
    const cursors = new CursorStore(path)
    await cursors.load()
    await new HubService(makeCtx(services).ctx, cursors).ingest('sess-1', { events: [{ type: 'turn/start', seq: 0, data: {} }] })

    const stored: unknown[] = []
    const handle = {
      read: vi.fn(async () => ({ events: [...services.log] })),
      append: vi.fn(async (events: unknown[]) => { stored.push(...events) }),
      flush: vi.fn(async () => {}),
      close: vi.fn(async () => {}),
    }
    const persistence = { open: vi.fn(async () => handle) }
    const { ctx } = makeCtx(services)
    const get = ctx.get.bind(ctx)
    ctx.get = (name: string) => (name === 'sessionPersistence' ? persistence : get(name))
    const hub = new HubService(ctx, cursors)
    await hub.start(Promise.resolve())
    expect(persistence.open).toHaveBeenCalledWith('sess-1', 'write')

    services.data.open.mockClear()
    await hub.ingest('sess-1', { events: [
      { type: 'step/start', seq: 1, data: {} },
      { type: 'turn/end', seq: 2, data: {} },
    ] })
    expect(stored).toMatchObject([{ type: 'step/start', seq: 1 }, { type: 'turn/end', seq: 2 }])
    expect(services.data.open).not.toHaveBeenCalled() // opening a Session would close the turn
    expect(handle.close).toHaveBeenCalled()
    expect(cursors.unfinished()).toEqual([])
  })

  it('releases the Session and its write lease only once the turn has ended (M-1270)', async () => {
    const services = makeServices()
    const detach = vi.fn()
    services.sessions.enter.mockReturnValue(detach)
    const cursors = new CursorStore(join(dir, 'cursors.json'))
    await cursors.load()
    const hub = new HubService(makeCtx(services).ctx, cursors)
    await hub.ingest('sess-1', { events: [{ type: 'turn/start', seq: 0, data: {} }] })
    expect(detach).not.toHaveBeenCalled()

    await hub.ingest('sess-1', { events: [{ type: 'turn/end', seq: 1, data: {} }] })
    expect(detach).toHaveBeenCalledOnce()
    expect(services.data.close).toHaveBeenCalledOnce()

    services.data.open.mockClear()
    await hub.ingest('sess-1', { events: [{ type: 'turn/start', seq: 2, data: {} }] })
    expect(services.data.open).toHaveBeenCalledWith('sess-1', { mode: 'write' })
  })

  it('rejects a new session that starts part-way', async () => {
    const services = makeServices()
    services.data.open.mockRejectedValueOnce(new Error('not found'))
    const cursors = new CursorStore(join(dir, 'cursors.json'))
    await cursors.load()
    const hub = new HubService(makeCtx(services).ctx, cursors)
    await expect(hub.ingest('sess-1', { events: [{ type: 'turn/start', seq: 7, data: {} }] }))
      .rejects.toMatchObject({ status: 409 })
    expect(services.data.create).not.toHaveBeenCalled()
  })

  it('reads events back in the multica-be response shape', async () => {
    const services = makeServices()
    const hub = new HubService(makeCtx(services).ctx, new CursorStore(join(dir, 'c.json')))
    await hub.ingest('sess-1', { events: [{ type: 'assistant/message', seq: 1, data: { n: 1 } }] })
    const page = await hub.read('sess-1', 0, 10)
    expect(page.session_id).toBe('sess-1')
    expect(page.events).toEqual([{ type: 'assistant/message', seq: 0, time: 1000, data: { n: 1 } }])
    await expect(hub.read('missing', 0, 10)).rejects.toMatchObject({ status: 404 })
  })

  it('registers both routes and serves GET/POST end to end', async () => {
    const services = makeServices()
    const { ctx, routes } = makeCtx(services)
    apply(ctx, { token: 'tok', cursorPath: join(dir, 'routes.json') })
    const prefix = routes.get('/multica/session-hub/sessions')!
    expect(prefix).toBeTypeOf('function')
    expect(routes.get('/multica/session-hub/health')).toBeTypeOf('function')

    const post = fakeReq(
      '/multica/session-hub/sessions/sess-2/events', 'POST', 'tok',
      { cwd: '/w', events: [{ type: 'assistant/message', seq: 1, data: { hi: 'there' } }] },
    )
    const postRes = fakeRes()
    await prefix(post, postRes)
    expect(postRes.statusCode).toBe(200)
    expect(JSON.parse(postRes.body).accepted).toBe(1)

    const getRes = fakeRes()
    await prefix(fakeReq('/multica/session-hub/sessions/sess-2/events?offset=0&limit=5', 'GET', 'tok'), getRes)
    expect(getRes.statusCode).toBe(200)
    expect(JSON.parse(getRes.body).events[0].data).toEqual({ hi: 'there' })

    const unauthorized = fakeRes()
    await prefix(fakeReq('/multica/session-hub/sessions/sess-2/events', 'GET'), unauthorized)
    expect(unauthorized.statusCode).toBe(401)

    const health = routes.get('/multica/session-hub/health')!
    const healthRes = fakeRes()
    health(fakeReq('/multica/session-hub/health'), healthRes)
    expect(JSON.parse(healthRes.body)).toEqual({ ok: true, service: 'dsh-session-hub' })
  })

  it('caps request bodies', async () => {
    const huge = { events: [{ type: 'x', seq: 1, data: 'a'.repeat(100) }] }
    await expect(readJsonBody(fakeReq('/', 'POST', undefined, huge), 10)).rejects.toMatchObject({ status: 413 })
  })
})
