/** Wire types for the session hub. Kept structural so the host plugin builds
 * against DSH 0.3.0 without importing its internal types at compile time. */

/** Plugin row config. Secret-bearing fields may be left empty and set by env. */
export interface Config {
  /** Bearer token expected on ingest/read calls. Defaults to MULTICA_DSH_HUB_TOKEN. */
  token?: string
  /** Durable JSON file of last-seen remote seqs, keyed by session id. */
  cursorPath?: string
  /** Raw request body ceiling in bytes. */
  maxBodyBytes?: number
}

/** How a message event joins the DSH surface; DSH refuses to append one without it. */
export interface SurfaceFields {
  surfaceOp?: 'append' | { op: 'replace'; startSeq: number; endSeq: number }
  sourceEventSeqs?: number[]
}

/** One event as forwarded by a worker runtime spool. */
export interface IngestEventInput extends SurfaceFields {
  type: string
  /** Remote sequence assigned by the worker's DSH. Used only for dedupe. */
  seq: number
  /** Raw DSH event payload. The hub assigns the local seq and time. */
  data: unknown
}

/** POST body. */
export interface IngestRequest {
  cwd?: string
  events: IngestEventInput[]
}

/** POST response. */
export interface IngestResponse {
  ok: true
  session_id: string
  accepted: number
  last_seq: number
}

/** One event in the GET response — the shape multica-be's dshhub client reads. */
export interface ReadEvent {
  type: string
  seq: number
  time: number
  data: unknown
}

/** GET response. */
export interface ReadResponse {
  session_id: string
  events: ReadEvent[]
}

/** An HTTP failure with a status the route handler writes verbatim. */
export class HubError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message)
    this.name = 'HubError'
  }
}

/** Minimum DSH 0.3.0 surface used by the hub. */
export interface SessionLike {
  append(type: string, data: unknown, surface?: SurfaceFields): { seq: number; time: number }
}

export interface SessionStoreLike {
  get(id: string): SessionLike | undefined
  prepare(data: unknown, options: { mode: 'create' | 'restore' }): SessionLike
  enter(session: SessionLike): () => void
  announce(session: SessionLike): void
  flush(session: SessionLike): Promise<boolean>
}

export interface ReadonlyDataLike {
  readEvents(from?: number, toExclusive?: number): Promise<readonly { type: string; seq: number; time: number; data: unknown }[]>
}

export interface SessionDataLike {
  create(id: string, meta?: { cwd?: string }): Promise<SessionDataLike>
  /** Store events the live session holds that were never published. */
  flush(): Promise<void>
  /** Release the write handle; idempotent. */
  close(): Promise<void>
  open(id: string, options: { mode: 'write' | 'read' }): Promise<SessionDataLike & ReadonlyDataLike>
  readonlyView(): ReadonlyDataLike
}

/** A write handle on a stored log, from `sessionPersistence`. */
export interface HandleLike {
  read(): Promise<{ events: readonly { type: string }[] }>
  append(events: readonly unknown[]): Promise<void>
  flush(): Promise<void>
  close(): Promise<void>
}

export interface PersistenceLike {
  open(id: string, access: 'write'): Promise<HandleLike>
}

export interface DshContextLike {
  get(name: string): unknown
  effect(disposerFactory: () => () => void, label?: string): () => void
}

const SESSION_ID = /^[A-Za-z0-9][A-Za-z0-9._-]*$/

/** Validate a session id before it reaches a route path or a storage key. */
export function assertSessionId(id: string): void {
  if (!SESSION_ID.test(id)) throw new HubError(400, 'invalid session id')
}

/** Parse and validate an ingest body without trusting its shape. */
export function parseIngestBody(value: unknown): IngestRequest {
  if (value === null || typeof value !== 'object') throw new HubError(400, 'body must be an object')
  const body = value as Record<string, unknown>
  if (!Array.isArray(body.events)) throw new HubError(400, 'events must be an array')
  const events: IngestEventInput[] = []
  for (const raw of body.events) {
    if (raw === null || typeof raw !== 'object') throw new HubError(400, 'each event must be an object')
    const event = raw as Record<string, unknown>
    if (typeof event.type !== 'string' || event.type === '') throw new HubError(400, 'event.type must be a non-empty string')
    if (typeof event.seq !== 'number' || !Number.isInteger(event.seq) || event.seq < 0) {
      throw new HubError(400, 'event.seq must be a non-negative integer')
    }
    events.push({
      type: event.type,
      seq: event.seq,
      data: event.data,
      // DSH validates these shapes itself when the event is appended.
      ...(event.surfaceOp === undefined ? {} : { surfaceOp: event.surfaceOp as SurfaceFields['surfaceOp'] }),
      ...(Array.isArray(event.sourceEventSeqs) ? { sourceEventSeqs: event.sourceEventSeqs as number[] } : {}),
    })
  }
  const cwd = typeof body.cwd === 'string' ? body.cwd : undefined
  return { cwd, events }
}
