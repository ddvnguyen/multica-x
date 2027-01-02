# Fork modules map (M-965, S3)

This document maps each MMX fork module to its feature flag, the files it
owns, and the upstream paths it hooks. Future upstream sync PRs must mark
every change touching a hooked upstream path as `adopt / ignore / later`
in the PR body. A change that grows the modified-upstream-file or
changed-line count above the recorded baseline fails the CI ratchet.

## 3-Tier Fork Boundary Rule

Every fork feature or customization must land in the lowest-coupling tier that can support it:

1. **Tier 1 — DSH Cordis plugins (`packages/dsh-plugin/`):** Self-contained runtime/UI capabilities isolated behind `src/fork.ts` and `src/client/island.css` (enforced by the `dsh-plugin` provenance lint gate).
2. **Tier 2 — Platform SDK & MCP (`packages/plugin-sdk/`, `server/internal/{askplanmcp,moctmcp}/`, `packages/dsh-session-hub/`):** Out-of-process tools and SDK plugins speaking documented HTTP/MCP contracts with zero edits to upstream core files.
3. **Tier 3 — Compile-time `*_mmx` seams (`*_mmx.go`, `server/pkg/db/queries/mmx_*.sql`, `packages/core/api/mmx/`, `packages/views/**/mmx/`):** Features that must integrate inside upstream call paths live in fork-owned sibling files wired via minimal 1–3 line hooks in the upstream file, gated by `MMX_*` feature flags where applicable.

## CI diff ratchet

`scripts/check-mmx-diff-ratchet.mjs` runs in the `changes` job of
`.github/workflows/ci.yml` on every PR/push. It compares HEAD against upstream
`v0.17.4` (`62f74502cde24882c5cced6ee8d96310112c1274`), counts upstream files
that differ from it and the added + deleted lines in those files, and fails
when either count exceeds the recorded baseline in
`docs/moct-x/fork-diff-baseline.json` (source of truth for the current
modified-file and changed-line counts).
Fork-only new files are ignored. After an upstream sync or a seam extraction
that shrinks the diff, lower the baseline with `node
scripts/check-mmx-diff-ratchet.mjs --write-baseline`. Raising the baseline is
allowed only for an Architect-approved bug fix that has no fork-only seam,
and the approval must be recorded in the PR.

## Fork-safe gofmt check

`bash scripts/check-gofmt-mmx.sh` enforces `gofmt -l` across all fork-only Go
files under `server/` (files absent from `upstream_base` in
`docs/moct-x/fork-diff-baseline.json`) plus any Go files changed relative to
`--base <rev>` (using `--diff-filter=ACMR` so deleted files do not error).
Untouched upstream Go files are excluded so upstream `AGENTS.md` and
`.github/workflows/ci.yml` stay untouched and the fork-diff ratchet does not
grow. It runs in `.github/workflows/mmx-gofmt.yml` alongside its unit tests
(`bash scripts/check-gofmt-mmx.test.sh`).

## Feature switches (default on)

All four MMX module switches default **on**. An operator turns a module off
with `FF_<KEY>=false` (or a YAML rule in `MULTICA_FEATURE_FLAGS_FILE`); off
state means the module's routes 404, its UI is hidden, and dispatch falls
back to upstream behavior. Data and schema are untouched either way.

| Flag key (env `FF_<KEY>`) | Const (backend) | Const (frontend) | Module |
| --- | --- | --- | --- |
| `mmx_tiers` | `featureflags.MmxTiers` | `MMX_TIERS_FLAG` | Tier picker + model-tier routing (incl. auto-tier) |
| `mmx_session_policy` | `featureflags.MmxSessionPolicy` | `MMX_SESSION_POLICY_FLAG` | Session policy (parked-session reclaim, thread sessions) |
| `mmx_ask_plan` | `featureflags.MmxAskPlan` | `MMX_ASK_PLAN_FLAG` | Ask/plan (native question cards + plans) |
| `mmx_decisions` | `featureflags.MmxDecisions` | `MMX_DECISIONS_FLAG` | Issue decisions (record/response) |
| `agent_role_type` | `featureflags.AgentRoleType` | `AGENT_ROLE_TYPE_FLAG` | Agent Role subtype (existing, default off, workspace-targeted) |

Helpers: `featureflags.MmxTiersEnabled`, `MmxSessionPolicyEnabled`,
`MmxAskPlanEnabled`, `MmxDecisionsEnabled`, `AgentRoleTypeEnabledForWorkspace`.

### Off-state enforcement (S3 part 2)

- Route gates: `Handler.RequireMmxTiers` / `RequireMmxAskPlan` /
  `RequireMmxDecisions` / `RequireMmxSessionPolicy`
  (`server/internal/handler/mmx_module_gate.go`) answer 404 when the flag
  is off; wired in `server/cmd/server/router.go` over the tiers CRUD +
  roles + members + clear-cooldown routes, the ask/plan task/plan/
  question-card routes (including the lead question-card routes and the
  issue `/questions` read), and the decisions queue/detail +
  decision-records/response routes. Presets (`/presets*`) and
  `/interactions` (ask/plan timeout + memory switch, mixed surface) are
  deliberately not gated in this slice.
- Session policy has no dedicated route: off state ignores the
  `session_policy` field on agent/runtime updates and resolves no
  effective policy at claim time (`mmxSessionPolicyEnabled` in
  `agent.go`, `runtime.go`, `daemon.go`); stored values are untouched.
- Frontend: the published flag map carries the default-on verdict
  (`EvaluateFrontendPublicFlags` overrides), and the `MMX_*_FLAG`
  constants are exported from `@multica/core/feature-flags`.
- CI diff ratchet: active in the `changes` job (see below).
- Tier-aware dispatch fallback in `server/internal/service/task.go` is
  implemented (M-965 S3 part 4): `applyTierResolutionWithOverride`
  returns upstream dispatch (no tier stamp) when `mmx_tiers` is off.
- Hot-file seam extraction & UI off-state flag hiding are complete
  (`v0.17.4` Tier-3 wave):
  - `server/pkg/db/queries/mmx_agent.sql` (+ regenerated `mmx_agent.sql.go`)
  - `server/internal/service/task_tier_enqueue_mmx.go` & `task_claim_mmx.go`
  - `server/internal/daemon/daemon_watchdog_mmx.go`, `daemon_session_mmx.go`, & `daemon_env_mmx.go`
  - `server/internal/handler/daemon_mmx.go` & `agent_mmx.go` (M-1225: daemon/agent claim, session-policy, tier/role and account fork hooks extracted out of upstream `daemon.go` / `agent.go`)
  - `packages/core/api/mmx/` (`schemas.ts`, `tiers.ts`, `ask-plan.ts`, `decisions.ts`, `memory.ts`, `runtimes.ts`, `transport.ts`, `index.ts`)
  - `packages/views/issues/components/mmx/` (`issue-detail-slots.tsx`, `use-issue-detail-mmx.ts`, `comment-card-mmx.tsx`, `mmx-flags.test.tsx`): honors `MMX_TIERS_FLAG`, `MMX_ASK_PLAN_FLAG`, and `MMX_DECISIONS_FLAG` off-state hiding and skips off-module queries while preserving default-ON behavior.
  - `packages/views/editor/extensions/mmx/` (`tier-pick-suggestion.tsx`): role preset filtering, auto-tier trigger helpers (`stripTransientTierTrigger`, `dismissAutoTierTrigger`, `autoTierTriggerEditors`), `roleTierKey`, `insertPlainMention`, `insertRoleWithTierPick`, `buildTierPickItems`, `activeTierMember`, `TierPickList`, `isTierPickTriggerAt`, `createTierPickSuggestion`, and `createTierPickExtension`.
  - `packages/views/agents/components/mmx/` (`agent-inspector-mmx.tsx`, alongside existing `agent-role-meta.ts`): `useAgentInspectorRoleMmx`, `TrustedAutomationSection`, `AgentTypeRow`, `AgentRoleSettingsRows`, `AgentTypeChangeDialog`, `AgentAccountRow`, `AgentFreebuffAccountRow`, `ImplementsRoleRow`, `ImplementerSummary`, and `RolePreviewRow` (gated by `AGENT_ROLE_TYPE_FLAG`).
  - `packages/views/common/task-transcript/mmx/` (`transcript-insights-mmx.tsx`): `useTranscriptInsightsMmx`, `useTranscriptInsightsData`, `TranscriptInsightTabSwitcher`, `TranscriptTrajectoryPanel`, and `TranscriptContextPanel` (including Recharts `LineChart`, gated by `useInsightTabsStore`).

## Module -> files / hooked upstream paths

### mmx_tiers (model tiers + auto-tier + tier pick)
- Backend: `server/internal/handler/model_tier.go`, `run_tier.go`,
  `agent_tiers_test.go`, `comment_tier_pick_test.go`,
  `create_issue_tier_pick_test.go`, `thread_tier_test.go`,
  `tier_pick_role_guard_test.go`, `agent_task_tier_response_test.go`.
- Frontend: `packages/core/api/client.ts` + `schemas.ts` (tier endpoints),
  `packages/views/issues/issue-detail.tsx` (tier pick slot).
- Hooked upstream paths: `server/internal/daemon/daemon.go` (tier capacity
  wiring), `server/internal/service/task.go` (tier-aware dispatch).

### run lease (M-1192, no feature flag)
- Backend: `server/internal/daemon/run_lease_mmx.go`,
  `server/cmd/multica/cmd_task_extend.go`,
  `server/pkg/taskfailure/failure_mmx.go`,
  `server/pkg/agent/supplement_mmx.go`.
- Hooked upstream paths: `server/internal/daemon/daemon.go` (backend wrap,
  question tracking, expired outcome), `health.go` (`/task/extend` route),
  `server/pkg/agent/dsh.go` (a notice never answers a pending question).
- Env: `MULTICA_RUN_LEASE_SLICE` (default `30m`, `0` disables),
  `MULTICA_RUN_LEASE_GRACE` (default `10m`). A steered notice starts the window at the
  run's next finished tool call (or after one slice without any).
- Enforced only where a run takes additional messages. OpenCode, CodeBuddy and
  Freebuff runs are not enforced.

### mmx_session_policy
- Backend: `server/internal/handler/session_policy.go`,
  `session_policy_db_test.go`, `session_policy_test.go`, `session.go`,
  daemon linked/parked session handlers.
- Hooked upstream paths: `server/internal/daemon/daemon.go` (session claim),
  `server/internal/service/task.go` (session policy on claim).

### mmx_ask_plan
- Backend: `server/internal/handler/askplan.go`, `askplan_*_test.go`,
  `issue_decision_record.go`.
- Frontend: `packages/views/issues/issue-detail.tsx` (ask/plan slot),
  `packages/views/issues/comment-card.tsx`.
- Hooked upstream paths: `packages/views/issues/issue-detail.tsx`,
  `packages/views/issues/comment-card.tsx`.

### mmx_decisions
- Backend: `server/internal/handler/decisions.go`, `decisions_test.go`,
  `comment_decision_test.go`, `issue_decision_response.go`,
  `issue_decision_record.go`.
- Frontend: `packages/views/issues/comment-card.tsx` (decision card).
- Hooked upstream paths: `packages/views/issues/comment-card.tsx`.

### agent_role (existing)
- Backend: `server/internal/handler/agent_role*.go`, `agent_role_route.go`.
- Frontend: `packages/core/agents/role-type.ts`, `packages/core/api/client.ts`,
  `packages/core/api/schemas.ts`, `packages/views/agents/*`.
- Hooked upstream paths: `server/internal/daemon/daemon.go` (role routing).

## Protected M-855 Office seams (do not touch in S3 refactors)
- `server/cmd/multica/cmd_skill.go` + `main.go` registration
- `server/internal/daemon/execenv/`
- `server/internal/daemon/initctx/`

## Hot-file merge seams (extracted to `*_mmx.go` / `queries/mmx_*.sql` / `packages/core/api/mmx/` / `packages/views/issues/components/mmx/`)
- `server/pkg/db/queries/agent.sql` -> `server/pkg/db/queries/mmx_agent.sql`
- `server/internal/daemon/daemon.go` -> `daemon_{watchdog,session,env}_mmx.go`
- `server/internal/service/task.go` -> `task_{tier_enqueue,claim}_mmx.go`
- `packages/core/api/client.ts` + `schemas.ts` -> `packages/core/api/mmx/*`
- `packages/views/issues/components/issue-detail.tsx` + `comment-card.tsx` -> `packages/views/issues/components/mmx/*`
- `packages/views/editor/extensions/mention-suggestion.tsx` -> `packages/views/editor/extensions/mmx/tier-pick-suggestion.tsx`
- `packages/views/agents/components/agent-detail-inspector.tsx` -> `packages/views/agents/components/mmx/agent-inspector-mmx.tsx`
- `packages/views/common/task-transcript/agent-transcript-dialog.tsx` -> `packages/views/common/task-transcript/mmx/transcript-insights-mmx.tsx`

## v0.17.4 upstream-hunk audit (M-1230)

Audited against upstream `v0.17.4` (`62f74502cde24882c5cced6ee8d96310112c1274`)
for `issue-detail.tsx`, `appearance-tab.tsx`, `daemon.go`,
`cmd_issue_question.go`, and `.github/workflows/release.yml`. Every diff hunk was
classified as **A — genuine upstream fix/improvement** (ported or already
present) or **B — deliberate fork divergence / Tier-3 seam** (documented below).

Restored upstream hunks (`1586cf417`): in `issue-detail.tsx`, subscriber-popover
rounded overflow, `onJumpToLatest` clearing the activity filter before a jump,
and `cancelActiveLandingRef` reset on completion; in `daemon.go`, repo-cache
partial-clone mode, pending env-root GC marks, terminal health-summary phases
(cancelled, rejected start, waiting/running directory lock), model-discovery
lifecycle context, and sparse-path copying in `convertReposForEnv`. The
`appearance-tab.tsx` v0.17.4 folder-label fix is present at HEAD.

| File | Deliberate fork divergences (B) |
| --- | --- |
| `packages/views/issues/components/issue-detail.tsx` | `mmx_ask_plan`/`mmx_decisions`/epic slots replace the upstream open-question dock, pill, visibility provider, jump hook and header question chip; `groupSubIssuesByStage` moved to `./epic-stage` and re-exported; `dialog`/`thread` variants (M-920/M-1062) with thread-hide sections and `threadHeader`; host storage/sidebar/tier/timeline-order/thread-landing/UI-scale hooks in `./mmx/use-issue-detail-mmx`; timeline `newestFirst`, pending-comment retry actions, mobile/chat-launcher spacing, minimap/header gating. |
| `packages/views/settings/components/appearance-tab.tsx` | `settings.appearance.*` strings moved to the `moct` locale namespace (`useT("moct")`); UI scale selector (`UI_SCALES`/`uiScale`). Upstream folder-label fix retained. |
| `server/internal/daemon/daemon.go` | Fork-owned hooks/seams: session-policy env; terminal outbox telemetry/replay fields; coworktree seam; host stats; Freebuff desktop/model-list/account loops; disk/storage loops; M-916 instance/drain claim lease; profile `commandName`; per-workspace startup registration failures; PowerContext handoff; interrupted/park reports; provider model qualification; MCP/ask capability wiring; worktree snapshot lock; GitHub identity and shared-cache env; DSH session/fork/summary clocks; run lease and first-output watchdog; env scrub keys. `gateResumeToReachableSession` delegates to `sessionStoreReachable` with identical rules (including antigravity's same-workdir check). |
| `server/cmd/multica/cmd_issue_question.go` | Fork CLI shim on the task-scoped native ask card: accepts upstream-shaped JSON (`text`/`questions`), maps to `/tasks/{id}/ask`, uses fork card limits and always offers a written answer; `--parent` is an accepted compatibility no-op. Upstream `--content`, `--content-stdin`, `--attachment` and `--idempotency-key` are intentionally omitted because the fork `/ask` POST is non-idempotent; help directs agents to `multica question list` before retrying. |
| `.github/workflows/release.yml` | Removed (595 lines). The fork ships web-only lanes (`ci.yml`, `deploy-main.yml`, `nightly.yml`, `promote-release.yml`) and no upstream desktop/mobile release artifacts; upstream had no v0.17.3→v0.17.4 change here. |

## Legacy bloat audit (report only)

Overlapping ask/plan/decision tables to audit for simplification/retirement:
- `agent_question_card` (migration 866)
- `native_question_answer` (877)
- `issue_decision_response` (880)
- `question` (888)
- `agent_plan*` (867)
- `issue_decision_record` (918)
- `jev_shadow_decision` (928-929)
- `task_step_telemetry` (936-937)
- disabled `dsh_detached.go` (server/pkg/agent) + `detached_recover.go`

Audit outcome: these tables overlap in storing question/answer/decision state
across three generations (native question cards, ask/plan, issue decisions).
Recommendation: keep `issue_decision_record` + `issue_decision_response` as the
canonical decision store, deprecate `agent_question_card`/`native_question_answer`
once ask/plan fully migrates to issue-decision records, and retire
`task_step_telemetry` in favour of M-855's `sessions.sqlite` telemetry views
(M-966). `dsh_detached.go` is retired by S5 (M-916). No deletion in S3;
each retirement needs its own plan + migration under `server/migrations/fork/`.
