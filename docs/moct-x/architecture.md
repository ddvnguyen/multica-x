# multica-moct-x architecture

Verified against `multica-moct` at `ac8a04078`; external claims are identified below.

The fork joins a Go/Postgres work plane to a separate MOCT memory service. The
server reads `DATABASE_URL` (`server/cmd/server/main.go:395`); the lane config
separately names a MOCT repository and data file (`deploy/dsh-z/dsh-z.env:37-43`).
The MOCT side is described as TypeScript and Turso in the historical seam
contract (`docs/moct-seam.md`); its internals were not independently checked.

```mermaid
flowchart LR
  UI["dsh plugin island"] -->|"host proxy"| BE["multica-be"]
  BE --> PG[("Postgres: work")]
  DA["daemon"] --> BE
  DA -->|"inject and MCP HTTP"| MO["moct-be"]
  MO --> DB[("Turso: memory")]
```

## Ownership and identity

The design assigns issue, task, agent and board state to Multica and memory
records to MOCT; the seam is an HTTP client, not a database handle
(`server/internal/moct/client.go:1-3`). This is the one-writer-per-entity
decision recorded in M-93/M-97; it is an architectural rule rather than a
proof about every external client. Multica's execution identity and MOCT's
knowledge profile are joined through prefixed workspace, agent, issue and
project refs (`server/internal/moct/refs.go:3-27`).

The dsh bridge carries a session id (`server/pkg/agent/dsh.go:211`). With
`MESSAGE_SINK=dsh`, dsh-runtime transcript frames are owned by the dsh
session store instead of reported as ordinary transcript frames. The server
keeps every frame it receives, so set the flag only on a machine whose session
store the server can read; a remote worker leaves it unset. Without the
flag the daemon uses a private per-runtime/agent root
(`server/internal/daemon/daemon.go:9038-9049,9308-9318`). This is a configured
choice, not an assertion that every lane has enabled it.

Transcript reads use one of two sources. When `MULTICA_DSH_WEB_URL` and
`MULTICA_DSH_HUB_TOKEN` are set, `server/pkg/dshhub` fetches the session's
events over HTTP from that DSH server's session hub; a worker machine needs no
shared filesystem with the Multica backend. An unavailable hub falls back to
the legacy `MULTICA_DSH_SESSION_STORE` local read when one is configured, then
to `task_message` rows (`server/internal/handler/dsh_hub.go`).

Memory and work state can diverge: failed pre-run injection returns an empty
block and the run continues (`server/internal/daemon/moct_memory.go:82-106`).
See [seam.md](seam.md) for the switch and tool failures.

## Report intake (Insights workspace)

`POST /api/feedback` keeps the upstream contract — the report dialog, the
per-user hourly rate limit and the `feedback` row are unchanged, and the
response shape stays compatible with older desktop/CLI clients. MMX adds one
fork hook (`server/internal/handler/feedback_mmx.go`): when both
`MMX_INSIGHTS_WORKSPACE_ID` and `MMX_INSIGHTS_PROJECT_ID` are set, a typed
report is filed as a labeled issue in that workspace/project. `type` and
`severity` become machine-readable issue labels (for `mmx-scan` / `mmx-retro`),
the screenshot and the full redacted client-log buffer become durable issue
attachments, and the source workspace, URL, version and host go in the issue
description. With either variable unset the behavior is pure upstream: the
report is stored and no issue is filed.

The former custom Reports page, queue read/patch APIs, screenshot route and
screenshot sweeper are removed; the `feedback list` / `feedback triage` CLI
subcommands are gone too (`feedback report` remains). Reports created before
this integration are converted by the one-off, idempotent
`server/cmd/backfill_insights_issues` command, which is run by an operator and
is deliberately not part of migrations or startup.

## Decision record summary

M-93/M-97 chose two services and one writer per entity over a single MOCT
backend with a Postgres-to-Turso shim; the consequence is an HTTP seam and
independent failure modes. The plugin consumes the fork through a public entry
and keeps its own React tree, rather than downgrading the fork or embedding an
iframe (`packages/dsh-plugin/FORK.md:21-31,52-58`). The owner chose to hide
selected UI areas rather than remove them (`packages/dsh-plugin/FORK.md:40-47`).
The external decision threads were not re-read for this update.

## Unverified

- Current MOCT backend internals and the live dsh-x topology are outside this checkout.
- The historical ADR summary and live cross-service behavior were not re-run.
