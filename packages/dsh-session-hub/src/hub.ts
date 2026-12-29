/** Session hub service: ingest remote events into a live DSH Session, and read
 * them back in the shape multica-be's dshhub client decodes. */
import type {
  DshContextLike,
  HandleLike,
  IngestEventInput,
  IngestRequest,
  IngestResponse,
  PersistenceLike,
  ReadonlyDataLike,
  ReadResponse,
  SessionDataLike,
  SessionLike,
  SessionStoreLike,
  SurfaceFields,
} from './types.js'
import { assertSessionId, HubError } from './types.js'
import { CursorStore } from './cursors.js'

interface LiveSession {
  session: SessionLike
  detach: () => void
  lastUsed: number
}

/** A stored log whose turn was cut off by a hub restart. Opening it as a Session
 * would make DSH close that turn, and the worker's remaining events would then
 * corrupt the log, so they are written to storage directly until the turn ends. */
interface UnfinishedLog {
  handle: HandleLike
  next: number
  open: boolean
  lastUsed: number
}

type HeldSession = LiveSession | UnfinishedLog

function turnOpen(events: readonly { type: string }[]): boolean {
  return events.findLast(event => event.type === 'turn/start' || event.type === 'turn/end')?.type === 'turn/start'
}

/** Structural DSH session services, resolved lazily so a missing service
 * produces a 503 on the route instead of disabling the whole plugin row. */
function sessionStore(ctx: DshContextLike): SessionStoreLike | undefined {
  return ctx.get('sessions') as SessionStoreLike | undefined
}

function sessionData(ctx: DshContextLike): SessionDataLike | undefined {
  return ctx.get('sessionData') as SessionDataLike | undefined
}

export class HubService {
  private readonly held = new Map<string, HeldSession>()
  private ready: Promise<void> = Promise.resolve()
  private readonly idleTtlMs: number

  constructor(
    private readonly ctx: DshContextLike,
    readonly cursors: CursorStore,
    idleTtlMs = 5 * 60 * 1000,
  ) {
    this.idleTtlMs = idleTtlMs
  }

  /** Take the write lease on every unfinished mirrored log, before anything else
   * on this server can reopen one. Ingest waits for this to finish. */
  start(load: Promise<void>, attempts = 20, delayMs = 500): Promise<void> {
    this.ready = load.then(async () => {
      const ids = this.cursors.unfinished()
      if (ids.length === 0) return
      // Persistence may mount after this plugin.
      for (let i = 0; this.ctx.get('sessionPersistence') === undefined; i++) {
        if (i >= attempts) return
        await new Promise(resolve => setTimeout(resolve, delayMs))
      }
      for (const id of ids) {
        const log = await this.openUnfinished(id).catch(() => undefined)
        if (log !== undefined) this.held.set(id, log)
      }
    })
    return this.ready
  }

  /** Ingest one batch of worker events. Returns the number actually appended. */
  async ingest(sessionId: string, body: IngestRequest): Promise<IngestResponse> {
    assertSessionId(sessionId)
    await this.ready
    const sessions = sessionStore(this.ctx)
    const dataService = sessionData(this.ctx)
    if (sessions === undefined || dataService === undefined) {
      throw new HubError(503, 'DSH session services are unavailable in this profile')
    }

    // Dedupe by remote seq. The spool resends a batch on retry, and a reconnect
    // restarts from the same file, so these duplicates are expected.
    const fresh = body.events.filter(event => event.seq > this.cursors.last(sessionId))
    if (fresh.length === 0) {
      return { ok: true, session_id: sessionId, accepted: 0, last_seq: this.cursors.last(sessionId) }
    }

    let held = this.held.get(sessionId)
    if (held === undefined) {
      held = await this.openOrCreate(dataService, sessions, sessionId, body.cwd, fresh[0]!.seq)
      this.held.set(sessionId, held)
    }
    held.lastUsed = Date.now()

    try {
      if ('handle' in held) {
        for (const event of fresh) await this.appendStored(held, sessionId, event)
        await held.handle.flush()
        if (!held.open) {
          // Balanced again: the next batch can go through a live Session.
          this.held.delete(sessionId)
          await held.handle.close()
        }
      } else {
        for (const event of fresh) this.appendEvent(held.session, sessionId, event)
        await sessions.flush(held.session)
        // Release the held Session once its turn settles so a later ingest
        // reopens from storage instead of pinning it in memory forever.
        if (fresh.some(event => event.type === 'turn/end')) {
          this.held.delete(sessionId)
          held.detach()
        }
      }
    } catch (error) {
      throw new HubError(400, `event append rejected: ${error instanceof Error ? error.message : String(error)}`)
    }

    const last = Math.max(...fresh.map(event => event.seq))
    this.releaseIdle()
    return { ok: true, session_id: sessionId, accepted: fresh.length, last_seq: last }
  }

  /** Append one remote event, translating the seqs it refers to. DSH assigns
   * the local seq and time, and requires the surface fields on message events. */
  private appendEvent(session: SessionLike, sessionId: string, event: IngestEventInput): void {
    const surface = this.localSurface(sessionId, event)
    const appended = surface === undefined
      ? session.append(event.type, event.data)
      : session.append(event.type, event.data, surface)
    this.cursors.commit(sessionId, event.seq, appended.seq, event.type)
  }

  private async appendStored(log: UnfinishedLog, sessionId: string, event: IngestEventInput): Promise<void> {
    const seq = log.next
    await log.handle.append([
      { type: event.type, seq, time: Date.now(), data: event.data, ...this.localSurface(sessionId, event) },
    ])
    log.next = seq + 1
    if (event.type === 'turn/start') log.open = true
    if (event.type === 'turn/end') log.open = false
    this.cursors.commit(sessionId, event.seq, seq, event.type)
  }

  private localSurface(sessionId: string, event: IngestEventInput): SurfaceFields | undefined {
    const local = (seq: number): number => this.cursors.local(sessionId, seq)
    const { surfaceOp, sourceEventSeqs } = event
    if (surfaceOp === undefined) return undefined
    return {
      surfaceOp: typeof surfaceOp === 'string'
        ? surfaceOp
        : { ...surfaceOp, startSeq: local(surfaceOp.startSeq), endSeq: local(surfaceOp.endSeq) },
      ...(sourceEventSeqs === undefined ? {} : { sourceEventSeqs: sourceEventSeqs.map(local) }),
    }
  }

  private async openUnfinished(sessionId: string): Promise<UnfinishedLog | undefined> {
    const persistence = this.ctx.get('sessionPersistence') as PersistenceLike | undefined
    if (persistence === undefined) return undefined
    let handle: HandleLike
    try {
      handle = await persistence.open(sessionId, 'write')
    } catch {
      return undefined
    }
    const read = await handle.read().catch(async (error: unknown) => {
      await handle.close().catch(() => {})
      throw error
    })
    if (!turnOpen(read.events)) {
      await handle.close()
      return undefined
    }
    return { handle, next: read.events.length, open: true, lastUsed: Date.now() }
  }

  private async openOrCreate(
    dataService: SessionDataLike,
    sessions: SessionStoreLike,
    sessionId: string,
    cwd: string | undefined,
    firstSeq: number,
  ): Promise<HeldSession> {
    const live = sessions.get(sessionId)
    if (live !== undefined) return { session: live, detach: () => {}, lastUsed: Date.now() }
    const unfinished = await this.openUnfinished(sessionId)
    if (unfinished !== undefined) return unfinished
    let data: SessionDataLike
    let mode: 'create' | 'restore' = 'restore'
    try {
      data = await dataService.open(sessionId, { mode: 'write' })
    } catch {
      // A log that starts part-way through a conversation cannot be replayed.
      if (firstSeq !== 0) throw new HubError(409, `new session must start at seq 0, got ${firstSeq}`)
      data = await dataService.create(sessionId, { cwd })
      mode = 'create'
    }
    const session = sessions.prepare(data, { mode })
    const detach = sessions.enter(session)
    sessions.announce(session)
    // Restoring appends a resume marker that no listener sees; store it now.
    if (mode === 'restore') await data.flush()
    return { session, detach, lastUsed: Date.now() }
  }

  /** Read a slice of the persisted log in the multica-be event shape. */
  async read(sessionId: string, offset: number, limit: number): Promise<ReadResponse> {
    assertSessionId(sessionId)
    const dataService = sessionData(this.ctx)
    if (dataService === undefined) throw new HubError(503, 'DSH session services are unavailable in this profile')
    let data: ReadonlyDataLike
    try {
      data = await dataService.open(sessionId, { mode: 'read' })
    } catch {
      throw new HubError(404, 'session not found')
    }
    const events = await data.readEvents(offset, offset + limit)
    return {
      session_id: sessionId,
      events: events.map(event => ({ type: event.type, seq: event.seq, time: event.time, data: event.data })),
    }
  }

  /** Release held entries that have been idle past the configured TTL. */
  releaseIdle(now: number = Date.now()): number {
    let released = 0
    for (const [id, held] of [...this.held.entries()]) {
      if ('open' in held && held.open) continue
      if (now - held.lastUsed < this.idleTtlMs) continue
      this.held.delete(id)
      try {
        if ('handle' in held) void held.handle.close().catch(() => {})
        else held.detach()
      } catch {
        // Best-effort.
      }
      released++
    }
    return released
  }

  /** Alias for {@link releaseIdle}. */
  release(...args: Parameters<HubService['releaseIdle']>): number {
    return this.releaseIdle(...args)
  }
  evictIdle(...args: Parameters<HubService['releaseIdle']>): number {
    return this.releaseIdle(...args)
  }
  sweep(...args: Parameters<HubService['releaseIdle']>): number {
    return this.releaseIdle(...args)
  }

  /** Detach every live session this hub entered when the plugin unloads. */
  dispose(): void {
    for (const held of this.held.values()) {
      try {
        if ('handle' in held) void held.handle.close().catch(() => {})
        else held.detach()
      } catch {
        // Unload is best-effort: a failed detach must not block the fiber.
      }
    }
    this.held.clear()
  }
}
