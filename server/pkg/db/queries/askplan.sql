-- S1-A1 (M-118) ask/plan queries: question cards (585) and revisioned plans
-- (586/587). All state transitions are compare-and-set on the row's current
-- status (and, for plans, on the revision fence), so a stale tool call or a
-- double verdict is a business 409, never a lost update. No foreign keys
-- (538 house style); teardown is application-owned via the task-cancel settle
-- below.

-- name: CreateAgentQuestionCard :one
INSERT INTO agent_question_card (
    id, workspace_id, issue_id, task_id, agent_id,
    status, context, questions, trigger_comment_id,
    timeout_action, timeout_seconds
) VALUES (
    @id, @workspace_id, @issue_id, @task_id, @agent_id,
    'open', sqlc.narg('context'), @questions, sqlc.narg('trigger_comment_id'),
    @timeout_action, sqlc.narg('timeout_seconds')
)
RETURNING *;

-- name: GetAgentQuestionCard :one
SELECT * FROM agent_question_card WHERE id = $1;

-- name: GetAgentQuestionCardInWorkspace :one
-- Workspace-scoped lookup for the Owner return digest actions: a card id from
-- another workspace matches no row, so confirm/reopen can 404 without ever
-- reading another workspace's card state.
SELECT * FROM agent_question_card
WHERE id = $1 AND workspace_id = $2;

-- name: ListOpenQuestionCardsByIssue :many
SELECT * FROM agent_question_card
WHERE issue_id = $1 AND status = 'open'
ORDER BY created_at DESC;

-- name: AnswerAgentQuestionCard :one
-- Single-answer enforcement (team-room assertDecisionOpen): the CAS on
-- status='open' means a second answer matches no row → pgx.ErrNoRows → the
-- handler maps it to 409. answers is stored verbatim in question order.
-- answered_by_type says WHO decided: 'member' for the Owner (or any workspace
-- member), 'agent' for the project lead answering on the Owner's behalf after
-- the M-332 escalation (answered_by is that agent's id), and 'auto_default'
-- when the M-709 timeout sweeper applied the card's declared defaults
-- (answered_by stays NULL — no person decided).
UPDATE agent_question_card
SET status = 'answered',
    answers = @answers,
    answered_by = @answered_by,
    answered_by_type = @answered_by_type,
    answered_at = now(),
    updated_at = now()
WHERE id = $1 AND status = 'open'
RETURNING *;

-- name: AttachAskPlanAnswerToPendingTask :one
-- M-500: the answer arrived while another run for the same (issue, agent) was
-- already queued (a comment trigger or the escalation lead run won the pending
-- slot). The answer CAS above already committed — rolling the answer back
-- would strand it — so the pending run carries the handoff instead: it gets
-- the answer/verdict evidence kind + ref and the rendered handoff note, and
-- the daemon prompt renders [ANSWER]/[PLAN VERDICT] for it (evidence branch
-- precedes the comment branch). Oldest pending run wins; there is at most one
-- per (issue, agent).
UPDATE agent_task_queue
SET handoff_note = @handoff_note,
    trigger_evidence_kind = @evidence_kind,
    trigger_evidence_ref_id = @evidence_ref_id
WHERE id = (
    SELECT id FROM agent_task_queue
    WHERE agent_task_queue.issue_id = @issue_id AND agent_task_queue.agent_id = @agent_id
      AND agent_task_queue.status IN ('queued', 'dispatched')
      -- A wakeup task carries its own [WAKEUP] handoff; the answer must never
      -- overwrite it. The pending-slot indexes exclude wakeups the same way,
      -- so the duplicate that led here is never one — this is belt only.
      AND (agent_task_queue.context IS NULL OR agent_task_queue.context->>'wakeup_id' IS NULL)
    ORDER BY created_at ASC
    LIMIT 1
)
RETURNING *;

-- name: EscalateAgentQuestionCard :one
-- M-332 escalation, once per card. The CAS on 'escalated_at IS NULL' is the
-- idempotency gate: a second sweep round (or a racing first one) matches no
-- row, so the lead is triggered exactly once and the comment is posted once.
-- The status is NOT touched: the card stays open for the Owner.
UPDATE agent_question_card
SET escalated_at = now(),
    updated_at = now()
WHERE id = $1 AND status = 'open' AND escalated_at IS NULL
RETURNING *;

-- name: EscalateAgentPlan :one
-- The plan half of the M-332 escalation: same once-only CAS, status untouched
-- (in_review stays in_review until a human verdict).
UPDATE agent_plan
SET escalated_at = now(),
    updated_at = now()
WHERE id = $1 AND status = 'in_review' AND escalated_at IS NULL
RETURNING *;

-- name: RemindAgentQuestionCard :one
-- M-362 reminder, once per card. The CAS on 'reminded_at IS NULL' is the
-- idempotency gate: a second sweep round (or a racing first one) matches no
-- row, so the bump fires exactly once. The status is NOT touched: the card
-- stays open for the Owner.
UPDATE agent_question_card
SET reminded_at = now(),
    updated_at = now()
WHERE id = $1 AND status = 'open' AND reminded_at IS NULL
RETURNING *;

-- name: RemindAgentPlan :one
-- The plan half of the M-362 reminder: same once-only CAS, status untouched
-- (in_review stays in_review until a human verdict).
UPDATE agent_plan
SET reminded_at = now(),
    updated_at = now()
WHERE id = $1 AND status = 'in_review' AND reminded_at IS NULL
RETURNING *;

-- name: WithdrawQuestionCardsByTask :exec
-- Cancel-while-parked settle (Architect amendment 3): withdrawing every open
-- card of a task batch just moved to a terminal status. No-op for tasks that
-- never parked (they own no open card).
UPDATE agent_question_card
SET status = 'withdrawn',
    withdrawn_at = now(),
    updated_at = now()
WHERE task_id = ANY(@task_ids::uuid[]) AND status = 'open';

-- name: CreateAgentPlan :one
INSERT INTO agent_plan (
    id, workspace_id, issue_id, task_id, agent_id, title, status, sections
) VALUES (
    @id, @workspace_id, @issue_id, @task_id, @agent_id, @title, 'draft', @sections
)
RETURNING *;

-- name: GetAgentPlan :one
SELECT * FROM agent_plan WHERE id = $1;

-- name: GetOpenAgentPlanByIssue :one
SELECT * FROM agent_plan
WHERE issue_id = $1 AND status IN ('draft', 'in_review', 'changes_requested')
LIMIT 1;

-- name: WriteAgentPlanSection :one
-- Section write with the revision fence: base_revision must equal the row's
-- current revision or the CAS matches no row (handler → 409 + current
-- revision, the port of team-room's stale_doc_revision business outcome).
-- The whole sections array is rewritten (single-writer tool contract); the
-- revision bumps on every accepted write, which is what fences the next
-- write, the submit and the verdict.
UPDATE agent_plan
SET sections = @sections,
    revision = revision + 1,
    updated_at = now()
WHERE id = $1 AND revision = @base_revision
  AND status IN ('draft', 'changes_requested')
RETURNING *;

-- name: SubmitAgentPlan :one
-- submit: draft or changes_requested -> in_review, fenced by revision.
-- Refusing a double submit at the same revision falls out of the CAS (a plan
-- already in_review matches neither status). Re-checking the planning gate is
-- the handler's job (it needs issue status + active tasks).
-- task_id and agent_id are refreshed to the submitting task/agent: after a
-- changes_requested → resume cycle or cross-agent takeover the caller is a
-- NEW task row (and possibly a new assignee), and both the block transition
-- and the cancel-while-parked settle must reach the plan through the task
-- that is parking NOW, not the original proposer.
UPDATE agent_plan
SET status = 'in_review',
    submitted_revision = @revision,
    task_id = @task_id,
    agent_id = @agent_id,
    updated_at = now()
WHERE id = $1 AND revision = @revision
  AND status IN ('draft', 'changes_requested')
RETURNING *;

-- name: RetireOrphanedPlanTask :one
-- M-708: retire a prior task parked on a plan verdict when a new task
-- supersedes or adopts the plan. Scoped to trigger_evidence_kind = 'plan_verdict'
-- so ask-parked tasks are never touched.
UPDATE agent_task_queue
SET status = 'cancelled',
    completed_at = now(),
    prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system',
    cancelled_by_id = NULL,
    cancelled_by_name = NULL
WHERE id = $1
  AND status = 'blocked'
  AND wait_reason = 'awaiting human answer'
  AND trigger_evidence_kind = 'plan_verdict'
RETURNING *;

-- name: SettleParkedAskPlanTask :one
-- M-928: settle a parked ask/plan task whose card was answered or verdict
-- applied and whose resume run (or pending-slot handoff) is now enqueued. The
-- parked row keeps its evidence kind + ref so the resume lineage stays
-- intact, but it is terminal now: sweeps and liveness checks must read zero
-- active human waits for the issue. CAS on blocked + wait_reason keeps a
-- concurrent cancel/timeout from double-settling.
UPDATE agent_task_queue
SET status = 'completed',
    completed_at = now(),
    wait_reason = NULL,
    prepare_lease_expires_at = NULL
WHERE id = $1
  AND status = 'blocked'
  AND wait_reason = 'awaiting human answer'
RETURNING *;

-- name: RecordAgentPlanReview :one
-- Verdict history append (587). Nothing here is ever updated.
INSERT INTO agent_plan_review (
    id, plan_id, plan_revision, verdict, comments, note, reviewed_by
) VALUES (
    @id, @plan_id, @plan_revision, @verdict, @comments, sqlc.narg('note'), @reviewed_by
)
RETURNING *;

-- name: ApproveAgentPlan :one
-- approve: in_review -> approved, fenced on the reviewed revision. Provenance
-- (approved_by/at) lives here because additive-only forbids an issue column.
UPDATE agent_plan
SET status = 'approved',
    approved_by = @reviewed_by,
    approved_at = now(),
    updated_at = now()
WHERE id = $1 AND status = 'in_review' AND submitted_revision = @revision
RETURNING *;

-- name: RequestAgentPlanChanges :one
-- changes_requested: in_review -> changes_requested. The revision does NOT
-- bump (team-room rule): the agent revises the same plan and resubmits at the
-- new revision its own write produced.
UPDATE agent_plan
SET status = 'changes_requested',
    updated_at = now()
WHERE id = $1 AND status = 'in_review' AND submitted_revision = @revision
RETURNING *;

-- name: CancelAgentPlan :one
-- cancel: any open state -> cancelled; final; frees the issue for a new plan
-- (idx_ap_one_open only covers the open statuses).
UPDATE agent_plan
SET status = 'cancelled',
    cancelled_at = now(),
    updated_at = now()
WHERE id = $1 AND status IN ('draft', 'in_review', 'changes_requested')
RETURNING *;

-- name: CancelPlansByTask :exec
-- Cancel-while-parked settle (amendment 3): same shape as
-- WithdrawQuestionCardsByTask. No-op for tasks with no open plan.
UPDATE agent_plan
SET status = 'cancelled',
    cancelled_at = now(),
    updated_at = now()
WHERE task_id = ANY(@task_ids::uuid[]) AND status IN ('draft', 'in_review', 'changes_requested');

-- name: CountActiveTasksForIssueExcluding :one
-- The plan-creation gate: "no other active task" (Architect-endorsed reading —
-- the caller is excluded because it is by definition running while it calls
-- plan create). 'blocked' is NOT active (parked holds no slot) and 'deferred'
-- is scheduled work, not executing work; both stay out of the tuple.
SELECT count(*) AS active
FROM agent_task_queue
WHERE issue_id = $1
  AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
  AND id <> sqlc.narg('excluded_task_id')::uuid;

-- name: ListParkedAskPlanSweepCandidates :many
-- M-131 timeout sweep candidate set. A parked ask/plan task is 'blocked' with
-- wait_reason 'awaiting human answer' (BlockTaskForAskPlan), but so is every
-- ANSWERED park — the parked row keeps the session after the resume enqueues —
-- so only rows whose evidence is still LIVE qualify: an open card or an
-- in_review plan. The park clock is the evidence row's own stamp: the card is
-- created immediately before the block, and SubmitAgentPlan sets the plan's
-- updated_at as its last write before the block. Both joins ride their partial
-- indexes (idx_aqc_task WHERE status='open', idx_ap_task WHERE status IN
-- ('draft','in_review','change_requested')), so the scan touches live evidence
-- only.
--
-- M-709: the ladder no longer escalates to an agent at the full timeout, so a
-- candidate is a live park that has not been handled yet. The reminder stamp
-- rides along so the sweeper can skip a second reminder attempt; it must NOT
-- drop the row, because a reminded 'wait' card/plan is still settled (silently)
-- at its full timeout. Settings come along because the effective timeout is per
-- project; the judgment itself happens in Go, one row at a time.
SELECT
    t.id AS task_id,
    t.issue_id,
    i.workspace_id,
    i.project_id,
    i.status AS issue_status,
    p.status AS project_status,
    w.settings AS workspace_settings,
    p.settings AS project_settings,
    c.id AS card_id,
    c.timeout_action,
    c.timeout_seconds,
    COALESCE(c.reminded_at, pl.reminded_at) AS reminded_at,
    COALESCE(c.created_at, pl.updated_at) AS parked_at
FROM agent_task_queue t
JOIN issue i ON i.id = t.issue_id
LEFT JOIN workspace w ON w.id = i.workspace_id
LEFT JOIN project p ON p.id = i.project_id
LEFT JOIN agent_question_card c ON c.task_id = t.id AND c.status = 'open'
LEFT JOIN agent_plan pl ON pl.task_id = t.id AND pl.status = 'in_review'
WHERE t.status = 'blocked'
  AND t.wait_reason = 'awaiting human answer'
  AND ((c.id IS NOT NULL AND c.status = 'open' AND c.escalated_at IS NULL)
       OR (pl.id IS NOT NULL AND pl.status = 'in_review' AND pl.escalated_at IS NULL))
ORDER BY COALESCE(c.created_at, pl.updated_at) ASC
LIMIT $1;

-- name: GetAgentQuestionCardForUpdate :one
-- M-131 expiry gate (amendment 2): the sweep transaction locks the evidence
-- row ITSELF, keyed by the parked task's trigger_evidence_ref_id. A concurrent
-- AnswerQuestionCard then blocks on this lock, and once the sweep commits its
-- status='open' CAS matches no row -> ErrQuestionCardClosed -> 409. First
-- answer wins with no double outcome, in either interleaving.
SELECT * FROM agent_question_card WHERE id = $1 FOR UPDATE;

-- name: GetAgentPlanForUpdate :one
-- M-131 expiry gate: same guarantee for ReviewPlan — a verdict arriving after
-- the sweep's plan-row lock fails its own status/revision CAS against the plan
-- this transaction already cancelled.
SELECT * FROM agent_plan WHERE id = $1 FOR UPDATE;

-- M-275: the plan page's review threads and section history.
--
-- A comment is anchored to a passage of one section (section_id + quote) and
-- may be a reply (parent_comment_id); it stays pending until a verdict sends
-- it, which stamps delivered_at/delivered_verdict once. The flat
-- agent_plan_review.comments list keeps its contract: the plan page's
-- comments are appended to it as their bodies.

-- M-348: `revision` is the plan revision the comment was made on (the
-- write-time base_revision, now persisted). NULL = predates the label.
-- name: CreateAgentPlanComment :one
INSERT INTO agent_plan_comment (
    id, workspace_id, plan_id, section_id, quote, body,
    parent_comment_id, author_user_id, revision
) VALUES (
    @id, @workspace_id, @plan_id, @section_id, @quote, @body,
    sqlc.narg('parent_comment_id'), @author_user_id, sqlc.narg('revision')
)
RETURNING *;

-- name: GetAgentPlanComment :one
-- A reply is validated against the plan it lands on before it is written.
SELECT * FROM agent_plan_comment WHERE id = $1;

-- name: ListAgentPlanComments :many
-- The plan page and the decision detail read a plan's whole thread set. Its
-- index is (plan_id, created_at), so this is the index order.
SELECT * FROM agent_plan_comment
WHERE plan_id = $1
ORDER BY created_at ASC;

-- name: ListUndeliveredAgentPlanComments :many
-- The verdict settles exactly the comments still waiting; idx_apc_pending
-- keeps this to the rows that are actually pending.
SELECT * FROM agent_plan_comment
WHERE plan_id = $1 AND delivered_at IS NULL
ORDER BY created_at ASC;

-- name: DeliverAgentPlanComments :exec
-- Stamped by the verdict that sends them, so a comment reaches the resumed
-- run exactly once and a replayed verdict re-sends nothing.
UPDATE agent_plan_comment
SET delivered_at = now(),
    delivered_verdict = @verdict
WHERE id = ANY(@ids::uuid[]) AND delivered_at IS NULL;

-- name: ResolveAgentPlanComment :one
-- Human-only, and a CAS on resolved_at IS NULL: resolving twice matches no row
-- (handler → 409), and the agent's text is never rewritten by a resolve.
UPDATE agent_plan_comment
SET resolved_at = now(),
    resolved_by = @resolved_by
WHERE id = $1 AND plan_id = $2 AND resolved_at IS NULL
RETURNING *;

-- name: CreateAgentPlanSectionVersion :exec
-- One row per accepted section write, by the agent or by a Human. ON CONFLICT
-- DO NOTHING makes a replay (the same plan revision writing the same section
-- twice) a no-op instead of a duplicate, and lets the lazy seed probe without
-- a read-then-write race.
INSERT INTO agent_plan_section_version (
    id, workspace_id, plan_id, section_id, revision, heading, markdown,
    writer_type, writer_id
) VALUES (
    @id, @workspace_id, @plan_id, @section_id, @revision, @heading, @markdown,
    @writer_type, sqlc.narg('writer_id')
)
ON CONFLICT (plan_id, section_id, revision) DO NOTHING;

-- name: ListAgentPlanSectionVersions :many
-- Newest first: the section history panel and the lazy seed's existence check.
SELECT * FROM agent_plan_section_version
WHERE plan_id = $1 AND section_id = $2
ORDER BY revision DESC;

-- name: ListAgentPlanSectionVersionsUpto :many
-- M-348 read-old-revision: every section's version at or before a revision,
-- newest per section first, so the handler keeps the first row per
-- section_id. DISTINCT ON picks per (plan_id, section_id) with the
-- revision ordering; the outer ORDER BY only stabilizes the scan.
SELECT DISTINCT ON (plan_id, section_id) *
FROM agent_plan_section_version
WHERE plan_id = $1 AND revision <= $2
ORDER BY plan_id, section_id, revision DESC;

-- name: UpdateAgentPlanSection :one
-- The Human's edit: rewrite the whole sections array and bump the revision,
-- fenced on base_revision AND on the statuses an edit is allowed in. When the
-- plan is in review the submitted_revision advances with the edit (M-275
-- decision 1), so the reviewer's own verdict rides their edit instead of
-- 409-ing against a revision their save produced.
UPDATE agent_plan
SET sections = @sections,
    submitted_revision = CASE WHEN status = 'in_review' THEN revision + 1 ELSE submitted_revision END,
    revision = revision + 1,
    updated_at = now()
WHERE id = $1 AND revision = @base_revision
  AND status IN ('draft', 'in_review', 'changes_requested')
RETURNING *;

-- name: CountPendingWaitQuestionCardsByWorkspace :one
SELECT count(*)::bigint AS count
FROM agent_question_card
WHERE workspace_id = $1 AND status = 'open' AND timeout_action = 'wait';

-- name: ListPendingWaitQuestionCardsByWorkspace :many
SELECT * FROM agent_question_card
WHERE workspace_id = $1 AND status = 'open' AND timeout_action = 'wait'
ORDER BY created_at DESC;

-- name: ListAutoDefaultAnsweredCardsSince :many
SELECT * FROM agent_question_card
WHERE workspace_id = $1
  AND status = 'answered'
  AND answered_by_type = 'auto_default'
  AND answered_at >= $2
ORDER BY answered_at DESC;

-- name: CountOpenPlansByWorkspace :one
SELECT count(*)::bigint AS count
FROM agent_plan
WHERE workspace_id = $1 AND status = 'in_review';

-- name: ListOpenPlansByWorkspace :many
SELECT * FROM agent_plan
WHERE workspace_id = $1 AND status = 'in_review'
ORDER BY updated_at DESC;

-- name: CountAutoDefaultAnsweredCardsSince :one
SELECT count(*)::bigint AS count
FROM agent_question_card
WHERE workspace_id = $1
  AND status = 'answered'
  AND answered_by_type = 'auto_default'
  AND answered_at >= $2;

-- name: ConfirmAutoDefaultQuestionCard :one
UPDATE agent_question_card
SET answered_by = $2,
    answered_by_type = 'member',
    answered_at = now(),
    updated_at = now()
WHERE id = $1
  AND status = 'answered'
  AND answered_by_type = 'auto_default'
RETURNING *;

-- name: ReopenAutoDefaultQuestionCard :one
-- M-833: a reopened auto-default becomes a normal wait card. It is then
-- listed in the Owner return digest (which selects open 'wait' cards) and
-- answerable through the standard answer route, instead of being stranded
-- open with an auto_approve policy nothing is waiting on.
UPDATE agent_question_card
SET status = 'open',
    answers = NULL,
    answered_by = NULL,
    answered_by_type = 'member',
    answered_at = NULL,
    timeout_action = 'wait',
    updated_at = now()
WHERE id = $1
  AND status = 'answered'
  AND answered_by_type = 'auto_default'
RETURNING *;
