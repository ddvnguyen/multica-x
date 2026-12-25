/** Session hub service: ingest remote events into a live DSH Session, and read
 * them back in the shape multica-be's dshhub client decodes. */
import type {
  DshContextLike,
  IngestEventInput,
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
      for (const event of fresh) this.appendEvent(held.session, sessionId, event)
      await sessions.flush(held.session)
    } catch (error) {
      throw new HubError(400, `event append rejected: ${error instanceof Error ? error.message : String(error)}`)
    }

    const last = Math.max(...fresh.map(event => event.seq))
    return { ok: true, session_id: sessionId, accepted: fresh.length, last_seq: last }
  }

  /** Append one remote event, translating the seqs it refers to. DSH assigns
   * the local seq and time, and requires the surface fields on message events. */
  private appendEvent(session: SessionLike, sessionId: string, event: IngestEventInput): void {
    const local = (seq: number): number => this.cursors.local(sessionId, seq)
    const { surfaceOp, sourceEventSeqs } = event
    const appended = surfaceOp === undefined
      ? session.append(event.type, event.data)
      : session.append(event.type, event.data, {
          surfaceOp: typeof surfaceOp === 'string'
            ? surfaceOp
            : { ...surfaceOp, startSeq: local(surfaceOp.startSeq), endSeq: local(surfaceOp.endSeq) },
          ...(sourceEventSeqs === undefined ? {} : { sourceEventSeqs: sourceEventSeqs.map(local) }),
        })
    this.cursors.commit(sessionId, event.seq, appended.seq)
  }

  private async openOrCreate(
    dataService: SessionDataLike,
    sessions: SessionStoreLike,
    sessionId: string,
    cwd: string | undefined,
  ): Promise<HeldSession> {
    const live = sessions.get(sessionId)
    if (live !== undefined) return { session: live, detach: () => {} }
    let data: SessionDataLike
    let mode: 'create' | 'restore' = 'restore'
    try {
      data = await dataService.open(sessionId, { mode: 'write' })
    } catch {
      data = await dataService.create(sessionId, { cwd })
      mode = 'create'
    }
    const session = sessions.prepare(data, { mode })
    const detach = sessions.enter(session)
    sessions.announce(session)
    // Restoring appends a resume marker that no listener sees; store it now.
    if (mode === 'restore') await data.flush()
    return { session, detach }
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
