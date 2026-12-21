/** Durable last-seen remote-seq cursor, one per session.
 *
 * The worker spool assigns a monotonically increasing seq per session. Keeping
 * the highest accepted value on disk makes an ingest retry, a reconnect, and a
 * hub restart idempotent without touching the event payloads: DSH itself owns
 * the local seq/time of each appended event. A corrupt or missing cursor file
 * degrades to "no cursor" (a replay), never a failed ingest.
 */
import { mkdir, readFile, rename, writeFile } from 'node:fs/promises'
import { dirname, join } from 'node:path'

export class CursorStore {
  private readonly cursors = new Map<string, number>()
  private writing: Promise<void> = Promise.resolve()
  private dirty = false

  constructor(readonly path: string) {}

  async load(): Promise<void> {
    try {
      const parsed = JSON.parse(await readFile(this.path, 'utf8')) as Record<string, unknown>
      for (const [id, seq] of Object.entries(parsed)) {
        if (typeof seq === 'number' && Number.isInteger(seq) && seq >= 0) this.cursors.set(id, seq)
      }
    } catch {
      // No file, or a torn one: an empty cursor is the safe fallback.
    }
  }

  /** Highest remote seq already accepted for a session (-1 when none). */
  last(sessionId: string): number {
    return this.cursors.get(sessionId) ?? -1
  }

  /** Record a newly accepted seq. Persistence is atomic and best-effort. */
  commit(sessionId: string, seq: number): void {
    if (seq <= this.last(sessionId)) return
    this.cursors.set(sessionId, seq)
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
