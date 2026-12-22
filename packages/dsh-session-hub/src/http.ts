/** Small HTTP helpers shared by the hub routes. */
import type { IncomingMessage, ServerResponse } from 'node:http'
import { timingSafeEqual } from 'node:crypto'
import { HubError } from './types.js'

/** Write a JSON response with a content type and no implicit caching. */
export function sendJson(res: ServerResponse, status: number, body: unknown): void {
  const payload = JSON.stringify(body)
  res.statusCode = status
  res.setHeader('content-type', 'application/json; charset=utf-8')
  res.setHeader('cache-control', 'no-store')
  res.end(payload)
}

/** Write an error body through the same path as a success response. */
export function sendError(res: ServerResponse, error: unknown): void {
  if (error instanceof HubError) {
    sendJson(res, error.status, { error: error.message })
    return
  }
  const message = error instanceof Error ? error.message : String(error)
  sendJson(res, 500, { error: message })
}

/**
 * Read an entire JSON body with a byte ceiling. A body larger than `maxBytes`
 * is rejected before it is buffered into memory.
 */
export async function readJsonBody(req: IncomingMessage, maxBytes: number): Promise<unknown> {
  const chunks: Buffer[] = []
  let size = 0
  for await (const chunk of req) {
    const buffer = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk as Uint8Array)
    size += buffer.length
    if (size > maxBytes) throw new HubError(413, 'request body too large')
    chunks.push(buffer)
  }
  if (size === 0) throw new HubError(400, 'empty body')
  try {
    return JSON.parse(Buffer.concat(chunks).toString('utf8')) as unknown
  } catch {
    throw new HubError(400, 'body is not valid JSON')
  }
}

/** Compare a caller-supplied bearer token with the configured one in constant time. */
export function authorize(req: IncomingMessage, expectedToken: string): void {
  if (expectedToken === '') throw new HubError(503, 'session hub token is not configured')
  const header = req.headers.authorization
  if (typeof header !== 'string' || !header.startsWith('Bearer ')) {
    throw new HubError(401, 'bearer token required')
  }
  const supplied = Buffer.from(header.slice('Bearer '.length), 'utf8')
  const expected = Buffer.from(expectedToken, 'utf8')
  if (supplied.length !== expected.length || !timingSafeEqual(supplied, expected)) {
    throw new HubError(401, 'invalid bearer token')
  }
}
