/**
 * Central session hub host plugin (M-966 / S6).
 *
 * Workers running `dsh-runtime` spool their session events to this endpoint.
 * The hub appends them through a LIVE DSH Session (`sessionData` → `prepare` →
 * `enter` → `announce` → `append` → `flush`), which is what makes the Web UI
 * live-follow `?dsh_session=<id>` and the SQLite persistence writer see the
 * events. A raw persistence handle would store rows but publish no events.
 *
 * The read endpoint returns the exact `{type, seq, time, data}` shape that
 * multica-be's `pkg/dshhub` client decodes, so both consumers share one source.
 */
import type { IncomingMessage, ServerResponse } from 'node:http'
import type { Config, DshContextLike } from './types.js'
import { HubError, parseIngestBody } from './types.js'
import { authorize, readJsonBody, sendError, sendJson } from './http.js'
import { CursorStore, defaultCursorPath } from './cursors.js'
import { HubService } from './hub.js'

/** Host face required by the Cordis fiber. */
export interface HubContext extends DshContextLike {
  webServer: {
    register(route: {
      kind: 'exact' | 'prefix'
      path: string
      handler: (req: IncomingMessage, res: ServerResponse) => void | Promise<void>
    }): () => void
  }
}

/** Cordis function-plugin exports. */
export const name = 'dsh-session-hub'
export const inject = ['webServer', 'connection', 'connection.authentication'] as const

const ROOT = '/multica/session-hub'
// A prefix route matches its path and anything below it, so no trailing slash.
const SESSIONS_PREFIX = `${ROOT}/sessions`
const HEALTH_PATH = `${ROOT}/health`
const SESSION_ROUTE = /^\/multica\/session-hub\/sessions\/([^/]+)\/events$/
const DEFAULT_MAX_BODY_BYTES = 32 * 1024 * 1024
const DEFAULT_LIMIT = 500
const MAX_LIMIT = 2000

interface ResolvedConfig {
  token: string
  cursorPath: string
  maxBodyBytes: number
}

/** Config may be absent entirely; env fills every field. */
export function resolveConfig(raw: unknown, env: NodeJS.ProcessEnv = process.env): ResolvedConfig {
  const config = raw !== null && typeof raw === 'object' ? (raw as Partial<Config>) : {}
  const token = config.token || env.MULTICA_DSH_HUB_TOKEN || ''
  const cursorPath =
    config.cursorPath || env.DSH_SESSION_HUB_CURSORS || defaultCursorPath(env.HOME)
  const maxBodyBytes = typeof config.maxBodyBytes === 'number' && config.maxBodyBytes > 0
    ? config.maxBodyBytes
    : DEFAULT_MAX_BODY_BYTES
  return { token, cursorPath, maxBodyBytes }
}

function intParam(value: string | null, fallback: number, max: number): number {
  if (value === null || value === '') return fallback
  const parsed = Number(value)
  if (!Number.isInteger(parsed) || parsed < 0) throw new HubError(400, 'invalid paging parameter')
  return Math.min(parsed, max)
}

/** Install the plugin row. Unconfigured rows still activate and answer 503. */
export function apply(ctx: HubContext, rawConfig?: unknown): void {
  const config = resolveConfig(rawConfig)
  const cursors = new CursorStore(config.cursorPath)
  const hub = new HubService(ctx, cursors)
  void hub.start(cursors.load()).catch(() => {})

  ctx.effect(() => {
    const off = ctx.webServer.register({
      kind: 'prefix',
      path: SESSIONS_PREFIX,
      handler: async (req, res) => {
        try {
          const url = new URL(req.url ?? '/', 'http://localhost')
          const match = SESSION_ROUTE.exec(url.pathname)
          if (match === null) {
            sendJson(res, 404, { error: 'unknown session hub route' })
            return
          }
          authorize(req, config.token)
          const encodedSessionId = match[1]
          if (encodedSessionId === undefined) {
            sendJson(res, 404, { error: 'unknown session hub route' })
            return
          }
          const sessionId = decodeURIComponent(encodedSessionId)
          if (req.method === 'GET') {
            const offset = intParam(url.searchParams.get('offset'), 0, Number.MAX_SAFE_INTEGER)
            const limit = intParam(url.searchParams.get('limit'), DEFAULT_LIMIT, MAX_LIMIT)
            sendJson(res, 200, await hub.read(sessionId, offset, limit))
            return
          }
          if (req.method === 'POST') {
            const body = parseIngestBody(await readJsonBody(req, config.maxBodyBytes))
            sendJson(res, 200, await hub.ingest(sessionId, body))
            return
          }
          sendJson(res, 405, { error: 'method not allowed' })
        } catch (error) {
          sendError(res, error)
        }
      },
    })
    const offHealth = ctx.webServer.register({
      kind: 'exact',
      path: HEALTH_PATH,
      handler: (_req, res) => sendJson(res, 200, { ok: true, service: 'dsh-session-hub' }),
    })
    return () => {
      off()
      offHealth()
      hub.dispose()
    }
  }, 'dsh-session-hub: session ingest and read')
}

export { HubService } from './hub.js'
export { CursorStore } from './cursors.js'
