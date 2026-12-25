# @multica-ai/dsh-session-hub

Host plugin for the single DSH 0.3.0 server. It exposes two bearer-authenticated
routes under `/multica/session-hub`:

- `POST /multica/session-hub/sessions/{id}/events` — append worker events to a
  live DSH Session. The body is
  `{ cwd?, events: [{ type, seq, data, surfaceOp?, sourceEventSeqs? }] }`.
  Message events must keep their surface fields, which DSH requires on append.
  `seq` is the worker's cursor; DSH assigns each event's real seq and time, and
  the hub translates surface references when the two differ. Events already seen
  (by remote seq) are dropped, including after a hub restart.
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

## Remote workers

Configure the hub only on workers that do **not** share the server's session
store. A worker that shares the store already writes the same log, and a second
writer would corrupt it.

The worker needs `MULTICA_DSH_HUB_URL` and `MULTICA_DSH_HUB_TOKEN` in the dsh
process environment. The Multica daemon does not pass inherited `MULTICA_*`
variables to agent processes, so set them in the script that launches `dsh`.

The runtime sends a session's earlier events ahead of its first live one, so a
resumed session is mirrored from seq 0. The hub answers 409 for a new session
that starts later, because DSH cannot read such a log.

## After a server restart

A mirrored run keeps going and the worker flushes its spool once the hub is
back. Opening an unfinished log as a Session makes DSH close its turn, so at boot
the hub takes the write lease on each such log and appends to storage directly
until the turn ends. If the worker dies mid-turn, the hub keeps that lease: the
session stays readable but cannot be continued from this server.
