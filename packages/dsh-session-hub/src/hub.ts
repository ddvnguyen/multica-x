/** Session hub service: ingest remote events into a live DSH Session, and read
 * them back in the shape multica-be's dshhub client decodes. */
import type {
  DshContextLike,
  IngestRequest,
  IngestResponse,
  ReadonlyDataLike,
  ReadResponse,
  SessionDataLike,
  SessionLike,
  SessionStoreLike,
} from './types.js'
import { assertSessionId, HubError } from './types.js'
import { CursorStore } from './cursors.js'

interface HeldSession {
  data: SessionDataLike
  session: SessionLike
  detach: () => void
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

  constructor(
    private readonly ctx: DshContextLike,
    readonly cursors: CursorStore,
  ) {}

  /** Ingest one batch of worker events. Returns the number actually appended. */
  async ingest(sessionId: string, body: IngestRequest): Promise<IngestResponse> {
    assertSessionId(sessionId)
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
      held = await this.openOrCreate(dataService, sessions, sessionId, body.cwd)
      this.held.set(sessionId, held)
    }

    try {
      for (const event of fresh) {
        // DSH assigns the local seq and time; the remote seq is only a cursor.
        // Message events carry surface fields that DSH requires on append. Their
        // seq references stay valid because a hub-created log mirrors the
        // worker's from seq 0.
        const { surfaceOp, sourceEventSeqs } = event
        if (surfaceOp === undefined) held.session.append(event.type, event.data)
        else held.session.append(event.type, event.data, { surfaceOp, ...(sourceEventSeqs === undefined ? {} : { sourceEventSeqs }) })
      }
      await sessions.flush(held.session)
    } catch (error) {
      throw new HubError(400, `event append rejected: ${error instanceof Error ? error.message : String(error)}`)
    }

    const last = Math.max(...fresh.map(event => event.seq))
    this.cursors.commit(sessionId, last)
    return { ok: true, session_id: sessionId, accepted: fresh.length, last_seq: last }
  }

  private async openOrCreate(
    dataService: SessionDataLike,
    sessions: SessionStoreLike,
    sessionId: string,
    cwd: string | undefined,
  ): Promise<HeldSession> {
    const existing = sessions.get(sessionId)
    if (existing !== undefined) {
      const data = await dataService.open(sessionId, { mode: 'write' })
      const session = sessions.prepare(data, { mode: 'restore' })
      const detach = sessions.enter(session)
      sessions.announce(session)
      return { data, session, detach }
    }
    let data: SessionDataLike
    try {
      data = await dataService.open(sessionId, { mode: 'write' })
    } catch {
      data = await dataService.create(sessionId, { cwd })
    }
    const session = sessions.prepare(data, { mode: 'restore' })
    const detach = sessions.enter(session)
    sessions.announce(session)
    return { data, session, detach }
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

  /** Detach every live session this hub entered when the plugin unloads. */
  dispose(): void {
    for (const { detach } of this.held.values()) {
      try {
        detach()
      } catch {
        // Unload is best-effort: a failed detach must not block the fiber.
      }
    }
    this.held.clear()
  }
}
