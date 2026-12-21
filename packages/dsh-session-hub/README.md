# @multica-ai/dsh-session-hub

Host plugin for the single DSH 0.3.0 server. It exposes two bearer-authenticated
routes under `/multica/session-hub`:

- `POST /multica/session-hub/sessions/{id}/events` — append worker events to a
  live DSH Session. The body is `{ cwd?, events: [{ type, seq, data }] }`;
  `seq` is the worker's cursor, while DSH assigns each event's real seq and
  time. Events already seen (by remote seq) are dropped, including after a hub
  restart.
- `GET /multica/session-hub/sessions/{id}/events?offset=&limit=` — return
  `{ session_id, events: [{ type, seq, time, data }] }`, the shape multica-be
  decodes.

`GET /multica/session-hub/health` is unauthenticated and reports readiness.

Configuration comes from the Cordis row and, for secrets, the process
environment:

- `MULTICA_DSH_HUB_TOKEN` — shared bearer token. Required; the routes answer
  503 until it is set.
- `DSH_SESSION_HUB_CURSORS` — optional durable cursor file path.

Appending goes through a live Session (`sessionData.open/create` →
`sessions.prepare` → `enter` → `announce` → `append` → `flush`) so the Web UI
live-follow and the SQLite persistence writer both observe the events.
