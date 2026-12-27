# MOCT seam contract v1

The typed seam between `multica-be`/the Multica daemon and `moct-be` (M-97
rules 1–4). This document is the contract; the implementation lives in
`server/internal/moct/` (the only package in this repo that talks to
moct-be). Version pinned to moct `43960c5`, verified live on 2026-10-26 (see
[Live-check verdict](#live-check-verdict)).

## Identity split

**Multica owns execution identity (what runs); MOCT owns the knowledge
profile (what it knows).** A Multica agent is addressed inside MOCT only by
its ref string — MOCT never learns Multica's auth, roles or user table, and
Multica never reads MOCT's database. moct-be is the only writer to the
memory store; every call from this repo is an HTTP call through
`server/internal/moct/`.

## Ref convention (D2)

Every cross-reference is a prefixed string; moct-be matches them as exact
strings. Builders: `WorkspaceRef`, `ExpertRef`, `IssueRef`, `ProjectRef` in
`server/internal/moct/refs.go`.

| MOCT field | Value |
|---|---|
| `workspaceId` | `multica:ws:<uuid>` (Multica workspace) |
| `expertId` | `multica:agent:<uuid>` (agent's knowledge profile) |
| `taskRef` / tag `{kind:"task"}` / inject `taskRef` | `multica:issue:<uuid>` |
| tag `{kind:"channel"}` / inject `channelRef` | `multica:project:<uuid>` |
| `actor` on agent writes | `{kind:"member", id:"multica:agent:<uuid>"}` |
| `actor` on human writes (browser seam) | `{kind:"human", id:"multica:user:<uuid>"}` |

Rules learned from moct-be (live-verified):

- An issue ref goes in **home refs and scope params only**. A note's
  `taskRef` field accepts `task:…` refs exclusively — sending
  `multica:issue:…` there is a 400. `server/internal/moct.NoteParams`
  therefore has no `taskRef` field at all.
- No registration is required: inject, search and get accept any
  `multica:agent:*` string. There is no expert registry to maintain.
- `workspaceId` and `expertId` are **required** on every read (400 without).

## Configuration — one switch for both halves

`MOCT_BASE_URL` on the **daemon** (e.g. `http://127.0.0.1:8310`) turns the
seam on: the daemon then fetches the inject block on claim and adds the `moct`
MCP server to every task it runs. Unset — the default everywhere but a lane
that runs moct-be — nothing changes: no block, no MCP entry, no warning.The same value is forwarded to the stdio server as its `MOCT_BASE_URL`.

The **server** reads the same variable for out-path 3: set it on `multica-be`
too (`server/internal/handler/moct_api.go`) or `/api/workspaces/{id}/moct/...`
answers 503 `moct-be is not configured` even while the daemon side works
(`server/internal/moctapi/proxy.go`). Two processes, one switch; a deploy that
sets only one of them is half-on — lane z does both in
`deploy/dsh-z/deploy.sh` (M-582).

`MOCT_BASE_URL` says a host *can* reach moct-be. A workspace says whether it
*wants* memory: `workspace.settings.moct_memory_inject` (S2-C, M-123) turns the
pre-run block off for that workspace. The server reads it on every claim and
sends `moct_memory_inject` on the claim response; the daemon fetches the inject
block only when the field is absent (a server that predates the switch) or true.
Absent means ON, end to end: the switch only ever subtracts, and upgrading a
deployment must not strip memory from every workspace that never touched it. The
`moct` MCP tools are not affected — that is the agent's deliberate pull.

## Team credentials (M-1167)

moct-be derives the writer's actor from the request credential, never from the
request body (`src/surfaces/http/team-auth.ts` in `moct`). Reads stay open
(`GET ...`, plus the POST read routes `POST /team/v1/memory/get`,
`/memory/inject`, `/rule-feed`, `/usage`, `/versions`, `/presence`); every
mutation in the allowlist (`POST /memory`, `PUT /memory/settings`,
`PATCH /memory/:id`, `POST /memory/:id/{widen,approve,retract,restore,purge}`,
`POST /team/v1/presence/heartbeat`) needs `Authorization: Bearer <token>` bound
to the actor it claims. A missing or unknown bearer answers `401
{ok:false,code:"UNAUTHORIZED"}`; a non-human bearer on a human-only verb
(settings, approve of a team-scoped rule, restore, purge) answers `403
HUMAN_ONLY`, and a presence heartbeat takes `actorRef`/`isOwner` from the
credential, so an agent cannot claim owner presence. The registry is
fail-closed: unset, empty or unreadable credentials answer 401 on every
mutation while reads keep working.

| Process | Variable | Shape |
|---|---|---|
| moct-be | `MOCT_TEAM_TOKENS`, or `MOCT_TEAM_TOKENS_FILE` naming a 0600 file (wins when set) | `{"<raw token>":{"kind":"human"\|"member","id":"multica:user:<uuid>"\|"multica:agent:<uuid>","isOwner":true?}}` |
| multica-be | `MOCT_HUMAN_TOKENS`, or `MOCT_HUMAN_TOKENS_FILE` (0600 file) | `{"multica:user:<uuid>":"<raw token>"}` — the human token the proxy attaches to the five human write routes (create, approve, retract, purge, presence heartbeat) |
| daemon | `MOCT_AGENT_TOKENS`, or `MOCT_AGENT_TOKENS_FILE` (0600 file), parsed once at startup | `{"multica:agent:<uuid>":"<raw token>"}` — injected into a run's `moct` MCP env as `MOCT_TEAM_TOKEN` only for the run's own agent |
| moct-mcp | `MOCT_TEAM_TOKEN` | the run's own bearer token; absent, reads work and writes answer 401 with an actionable tool error |

Tokens are at least 32 characters with no whitespace; only a `human` entry may
set `isOwner:true`. Out-path 3 (the browser proxy) refuses the five human write
routes for an unprovisioned member, a machine credential (task token, MCP
token, agent token) and answers `403` without calling moct-be; reads forward
without a credential. The proxy's `MOCT_HUMAN_TOKENS` map is per deployment:
multica-be attaches the member's token, and moct-be resolves it back to the
actor, so the two share one trust boundary.

On lane z the canonical store is `$LANE_ROOT/data/moct-team-tokens.json`
(0600, never committed, `MOCT_TOKEN_SOURCE_FILE`). `deploy/dsh-z/deploy.sh`
derives the two id -> token views from it (`deploy/dsh-z/moct-token-files.mjs`)
and the env files carry only the `*_FILE` paths (`MOCT_TEAM_TOKENS_FILE` in
`moct-z/env`, `MOCT_HUMAN_TOKENS_FILE` in `multica-be/env`,
`MOCT_AGENT_TOKENS_FILE` in `multica-daemon-z.env`), never JSON — systemd
`EnvironmentFile` quoting is fragile. A missing store writes empty maps and
every mutation fails closed until an operator provisions it.

## Out-path 1 — pre-run inject

On claim, the daemon calls (`moctInjectPrompt` in
`server/internal/daemon/moct_memory.go`):

```
GET /team/v1/memory/inject?workspaceId=<multica:ws:…>&expertId=<multica:agent:…>
    &taskRef=<multica:issue:…>&channelRef=<multica:project:…>
```

Response: `{entries:[{id,type,title,body,attrs,home,priority,pinned,tokens}],
omitted, duplicates, conflicts, tokens, layerTokens, index}` — a
prompt-ready block, newest/highest priority first, capped by
`layerTokens` (default 1000). Only `status:"active"` records inject.

The daemon prepends the entries to the task prompt. Go type:
`moct.Inject` / `moct.Injection`; the prompt hook is `WithMoctInject`, and it
is the one run-scoped block that goes *ahead* of the task instruction rather
than behind it.

**Narrowing semantics (live):** the inject buckets match `home {kind,ref}`
exactly per bucket — task, channel, team, expert — so `taskRef` really does
scope the block to one issue. Omitting a ref skips that bucket.

## Out-path 2 — on-demand tools (`multica moct-mcp`)

A stdio MCP server named `moct`, added by the daemon to the task's merged MCP
config and merged by server name — the same overlay-wins rule as the per-task
overlay (`server/internal/handler/mcp_overlay.go:22`, implemented on the daemon
side by `mergeTaskRemoteMCPConfig`). The entry is `server/internal/moctmcp/`
served by the `multica moct-mcp` subcommand, built on `server/internal/moct/`.
The command is the running `multica` binary itself, so there is no second
artifact to install. Refs are passed as **env**, never as tool arguments — a
run cannot read or write outside its own scope:

| Env | Value |
|---|---|
| `MOCT_BASE_URL` | e.g. `http://127.0.0.1:8110` |
| `MOCT_WORKSPACE_ID` | `multica:ws:…` |
| `MOCT_EXPERT_ID` | `multica:agent:…` — the run's own write identity |
| `MOCT_READ_EXPERT_ID` | `multica:agent:…` (optional) — widen reads to a Role's knowledge scope; writes stay attributed to `MOCT_EXPERT_ID` and may not target the Role's expert home. Unset keeps the single-expert seam. Live since M-542: the daemon sets it from the claim's `moct_read_expert_id` whenever the run's Agent implements a Role, and the pre-run inject merges a labeled read-only Role section with the Agent's own (budget split). |
| `MOCT_TASK_REF` | `multica:issue:…` |
| `MOCT_CHANNEL_REF` | `multica:project:…` (optional) |
| `MOCT_TEAM_TOKEN` | the run's own bearer token (M-1167), injected only when the daemon's `MOCT_AGENT_TOKENS` map names `MOCT_EXPERT_ID`; absent, reads still work and `memory_note` answers 401 with a tool error naming `MOCT_TEAM_TOKEN` |

| Tool | Client method | Endpoint |
|---|---|---|
| `memory_search` | `moct.Search` | `GET /team/v1/memory` |
| `memory_get` | `moct.Get` | `POST /team/v1/memory/get` |
| `memory_note` | `moct.Note` | `POST /team/v1/memory` |

Tool-input contract:

- `memory_search`: `q`, `types`, `homes`, `status`, `limit`, `cursor`;
  scope comes from env.
- `memory_get`: `ids` (1–10); scope comes from env. Ids outside the scope
  come back in `missing`, never as data.
- `memory_note`: `type`, `title`, `body`, `attrs`, `home`, `supersedes`,
  `supersedesVersion`, `retract`, `retractVersion`, `retractReason`;
  `workspaceId` and `actor` come from env. The default home for a run is
  the task home `{kind:"task", ref:$MOCT_TASK_REF}`, or the team home
  `{kind:"team", ref:$MOCT_WORKSPACE_ID}` when the run has no issue.
  `{kind:"team"}` without a ref fills in this run's workspace.
  `supersedes:<id>` replaces the caller's own record (retired once the new
  one is active; `attrs.supersedes` is promoted, not 403'd).
  `retract:<id>` withdraws the caller's own record with no replacement.

Write semantics the tool must surface to the agent (live-verified):

- Near-duplicate titles hold the write: `record == null` plus
  `nearMatches` — resend with `confirmNew: true` to write anyway.
- Under moct-be's default `expertApproval:"required"`, a worker's
  `rule`/`decision`/`how_to_work` lands `status:"pending"` and does **not**
  inject until approved; the response `notice` says so. A `convention`
  activates immediately; `task`/`branch` writes are 403 for anyone who is
  not an orchestrator or the human.
- Types allowed at a task home: `decision` (and `task`, which Multica refs
  cannot satisfy — see above). A `decision` requires
  `attrs.decidedBy` and `attrs.sourceRef`.

## Out-path 3 — browser reads (shared MOCT views)

S3 moved the Memory overview, Connection and Interactions settings, and each
agent's Memory section into `packages/views/moct`. Both `apps/web` and the dsh
plugin mount those same components. The SPA calls the same-origin `/api`
routes; the dsh panel reaches them through its existing `/multica/api` host
transport. The plugin has no separate `/moct` route or direct moct-be transport.

The browser calls `/api/workspaces/{id}/moct/...`. Multica-be verifies workspace
membership, supplies the actor and workspace scope to moct-be, checks that an
agent is in the workspace when needed, and enforces owner/admin access for
approve and retract. The shared UI hides those decision controls for members;
the server remains authoritative. The backend's closed allow-list covers
memory listing, record reads, versions, usage, approval and retraction. A
record from another workspace is never exposed through an identifier lookup.
For the five human write routes (create, approve, retract, purge, presence
heartbeat) the proxy attaches the member's `MOCT_HUMAN_TOKENS` credential
instead of the caller's own (M-1167); a machine credential (task token, MCP
token, agent token) is refused with 403, and a member with no provisioned
human token is refused with 403 without calling moct-be. Reads forward with no
credential.

The shared page keeps the original filters and client-side agent narrowing.
It sends `baseVersion` with each decision, displays server refusals, and reloads
the record after a decision. It does not edit record text, home or pin or add
writer operations to the browser API.

## Panel settings (S2-C, M-123)

Two settings the dsh panel's MOCT group reads and writes, both ordinary
multica-be routes behind the same session gate as everything else:

| Route | Who | Meaning |
|---|---|---|
| `GET /api/workspaces/{id}/moct` | member | `{memory_inject, memory_inject_set, editable}` |
| `PUT /api/workspaces/{id}/moct` | owner/admin | flips the pre-run switch above |
| `GET /api/workspaces/{id}/interactions` | member | the ask/plan wait, its bounds, `editable`, and every project override |
| `PUT /api/workspaces/{id}/interactions` | owner/admin | `{timeout_seconds}`; `null` clears back to the default |
| `PUT /api/projects/{id}/interactions` | owner/admin | `{timeout_seconds}`; `null` clears back to the workspace value |

The values live in the existing `workspace.settings` / `project.settings`
objects under `moct_memory_inject` and `ask_plan_timeout_seconds`, one key per
request (`SetWorkspaceSetting` / `SetProjectSetting`) so two admins editing
different keys cannot overwrite each other. `ask_plan_timeout_seconds` is
bounded to 60–86400 seconds and defaults to 300; no route here cancels a parked
run or resumes one, and a cleared key falls back to the compiled-in default
rather than pinning today's value.

### Escalation ladder (M-332)

When the wait runs out the sweeper **escalates once** and never cancels: the
card stays open (a plan stays `in_review`), the parked run stays `blocked`, and
the evidence row is stamped `escalated_at` so later rounds leave it alone. The
escalation posts one system comment stating the rule and triggers the project
lead — a queued run for an agent lead, an action-required inbox row for a member
lead.

The lead may answer an escalated card on the Owner's behalf only when the
approved plan or the Owner's recorded decisions cover the decision, or it is
reversible; otherwise it leaves the card and says so in one reply.

| Route | Who | Meaning |
|---|---|---|
| `GET /api/question-cards/{id}` | lead agent (task token) | read an escalated card and its options |
| `POST /api/question-cards/{id}/lead-answer` | lead agent (task token) | `{answers:[{selected,text}]}`, stored with `answered_by_type='agent'` |

Both routes are outside the workspace path the way `/api/questions/{id}/answer`
is: the lead's run is handed the card id by the escalation comment. They refuse
a member session, an agent that is not the issue project's lead, and a card that
has not been escalated (`card_not_escalated`). The answer keeps the human
route's first-answer-wins CAS: whoever answers second gets `card_closed`, and
the original parked run resumes with a handoff that names the lead as deciding
on the Owner's behalf. A plan verdict still has no lead path — it stays the
Owner's alone, and the escalation comment records that gap.

## Scope semantics (search / get)

Visibility = same workspace **AND** any one of: tag `team` = workspaceId,
tag `expert` = expertId, or a tag in `channels`/`tasks`. The tags are
**OR-ed**: adding `tasks=<issue>` widens, it does not narrow — every
`decision` carries a `team` tag and is therefore visible workspace-wide.
Per-issue narrowing in search comes from `q` keywords; per-issue narrowing
for prompt injection comes from inject's task bucket. `all=1` drops the tag
filter but keeps the workspace.

## Failure mode — memory never blocks a task

If moct-be is down, unreachable, times out (10s default) or answers 5xx,
the caller logs a warning and proceeds **without memory**:

- `errors.Is(err, moct.ErrUnavailable)` — transport failure / backend down.
- `errors.As(err, &apiErr)` — moct-be answered 4xx/5xx (`Code` +
  `Message` from its `{ok:false,code,error}` envelope).

Any error on the inject path degrades the same way; no error on this path
is ever fatal to a run. Client validation errors (missing scope, >10 ids)
are programming bugs and are returned as plain errors.

The stdio server follows the same rule from the other side: a moct-be that is
down, unconfigured or unparseable makes every tool call answer `isError:true`,
and `multica moct-mcp` stays alive. An ACP/dsh runtime fails a whole session
when a stdio MCP server exits (`server/pkg/agent/acp_session.go`), so exiting
would be exactly the "memory blocks a task" failure this contract forbids.

## Live-check verdict

Run 2026-10-26 against a loopback moct-be (`127.0.0.1:8110`, no auth,
scratch DB, moct `43960c5`); raw request/response evidence attached to
M-98. Results:

- **inject filters on `multica:*` refs** — positive and negative controls on
  task, channel and expert buckets all discriminated exactly;
- **search/get filter by exact tag match** with the OR-scope caveat above;
- **no registered expert required** for any read; missing
  `workspaceId`/`expertId` → 400;
- write constraints: `taskRef` must be `task:…` (400), `type=task`
  impossible for Multica refs (403 worker / 400 human), worker writes of
  rule/decision/how_to_work are `pending` under default settings,
  near-match dedupe needs `confirmNew`;
- **no moct-be schema change needed — no issue filed in `ddvnguyen/moct`.**
