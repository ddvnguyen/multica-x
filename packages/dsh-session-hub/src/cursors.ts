/** Durable last-seen remote-seq cursor, one per session.
 *
 * The worker spool assigns a monotonically increasing seq per session. Keeping
 * the highest accepted value on disk makes an ingest retry, a reconnect, and a
 * hub restart idempotent without touching the event payloads: DSH itself owns
 * the local seq/time of each appended event. A corrupt or missing cursor file
 * degrades to "no cursor" (a replay), never a failed ingest.
 *
 * A restored session appends markers of its own, so the local seq can drift from
 * the remote one. `shifts` records where the offset changed, so references made
 * by later events can be translated.
 */
import { mkdir, readFile, rename, writeFile } from 'node:fs/promises'
import { dirname, join } from 'node:path'

interface Cursor {
  seq: number
  /** [first remote seq, local minus remote] wherever that offset changed. */
  shifts: [number, number][]
  /** Set while the last accepted turn has not ended. */
  open?: boolean
}

export class CursorStore {
  private readonly cursors = new Map<string, Cursor>()
  private writing: Promise<void> = Promise.resolve()
  private dirty = false

  constructor(readonly path: string) {}

  async load(): Promise<void> {
    try {
      const parsed = JSON.parse(await readFile(this.path, 'utf8')) as Record<string, unknown>
      for (const [id, value] of Object.entries(parsed)) {
        const { seq, shifts, open } = typeof value === 'number' ? { seq: value, shifts: [] } : (value ?? {}) as Partial<Cursor>
        if (typeof seq === 'number' && Number.isInteger(seq) && seq >= 0) this.cursors.set(id, { seq, shifts: shifts ?? [], ...(open ? { open } : {}) })
      }
    } catch {
      // No file, or a torn one: an empty cursor is the safe fallback.
    }
  }

  /** Sessions whose last accepted turn has not ended. */
  unfinished(): string[] {
    return [...this.cursors].filter(([, cursor]) => cursor.open).map(([id]) => id)
  }

  /** Highest remote seq already accepted for a session (-1 when none). */
  last(sessionId: string): number {
    return this.cursors.get(sessionId)?.seq ?? -1
  }

  /** Local seq of an already accepted remote seq. */
  local(sessionId: string, remoteSeq: number): number {
    const shift = this.cursors.get(sessionId)?.shifts.findLast(([from]) => from <= remoteSeq)
    return remoteSeq + (shift?.[1] ?? 0)
  }

  /** Record a newly accepted event. Persistence is atomic and best-effort. */
  commit(sessionId: string, seq: number, localSeq: number = seq, type?: string): void {
    if (seq <= this.last(sessionId)) return
    const shifts = this.cursors.get(sessionId)?.shifts ?? []
    const open = type === 'turn/start' || (type !== 'turn/end' && this.cursors.get(sessionId)?.open === true)
    if (localSeq - seq !== (shifts.at(-1)?.[1] ?? 0)) shifts.push([seq, localSeq - seq])
    this.cursors.set(sessionId, { seq, shifts, ...(open ? { open } : {}) })
    this.dirty = true
    this.scheduleWrite()
  }

  private scheduleWrite(): void {
    if (!this.dirty) return
    this.dirty = false
    const write = this.writing
      .catch(() => undefined)
      .then(async () => {
        await mkdir(dirname(this.path), { recursive: true })
        const temp = `${this.path}.${process.pid}.tmp`
        await writeFile(temp, JSON.stringify(Object.fromEntries(this.cursors)), 'utf8')
        await rename(temp, this.path)
      })
      .catch(() => {
        // A failed cursor write must never fail the ingest it accompanies.
        this.dirty = true
      })
    this.writing = write
  }
}

/** Default cursor path under the DSH home, kept separate from the session store. */
export function defaultCursorPath(home: string | undefined): string {
  return join(home ?? '.', '.dsh', '.segments', 'session-hub-cursors.json')
}
