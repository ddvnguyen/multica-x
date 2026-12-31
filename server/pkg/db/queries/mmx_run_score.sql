-- name: UpsertMmxTaskIntake :one
INSERT INTO mmx_task_intake (
    issue_id, complexity_tier, complexity_score, scope_repos, scope_layer,
    scope_ac_count, scope_est_files, expected_worktime_min, expected_eff_tokens,
    expected_turns, expected_handoffs, locked_at, source
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
)
ON CONFLICT (issue_id) DO UPDATE SET
    complexity_tier = EXCLUDED.complexity_tier,
    complexity_score = EXCLUDED.complexity_score,
    scope_repos = EXCLUDED.scope_repos,
    scope_layer = EXCLUDED.scope_layer,
    scope_ac_count = EXCLUDED.scope_ac_count,
    scope_est_files = EXCLUDED.scope_est_files,
    expected_worktime_min = EXCLUDED.expected_worktime_min,
    expected_eff_tokens = EXCLUDED.expected_eff_tokens,
    expected_turns = EXCLUDED.expected_turns,
    expected_handoffs = EXCLUDED.expected_handoffs,
    locked_at = COALESCE(mmx_task_intake.locked_at, EXCLUDED.locked_at),
    source = EXCLUDED.source,
    updated_at = now()
WHERE mmx_task_intake.locked_at IS NULL
RETURNING id, issue_id, complexity_tier, complexity_score, scope_repos, scope_layer,
    scope_ac_count, scope_est_files, expected_worktime_min, expected_eff_tokens,
    expected_turns, expected_handoffs, locked_at, source, created_at, updated_at;

-- name: GetMmxTaskIntakeByIssue :one
SELECT id, issue_id, complexity_tier, complexity_score, scope_repos, scope_layer,
    scope_ac_count, scope_est_files, expected_worktime_min, expected_eff_tokens,
    expected_turns, expected_handoffs, locked_at, source, created_at, updated_at
FROM mmx_task_intake
WHERE issue_id = $1;

-- name: UpsertMmxRunScore :one
INSERT INTO mmx_run_score (
    task_id, issue_id, workspace_id, agent_id, agent_role, runtime_id, tier_id,
    model_id, model_quality, warm_session, complexity_tier,
    init_hash, context_manifest_json, digest_bypass_ok,
    queue_wait_sec, wall_clock_sec, active_worktime_sec, time_to_first_output_sec,
    worktime_ratio, lease_extensions_count,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_hit_ratio,
    effective_tokens, cost_usd_est, cost_model, cost_per_complexity, init_context_tokens,
    init_budget_ok, context_peak_pct,
    turns_count, steps_count, turns_ratio, compaction_count, subagent_spawns,
    tools_used_json, mcp_servers_used, total_tool_calls, tool_error_count, tool_error_rate,
    repeat_tool_loops,
    skills_injected, skills_loaded, skills_loaded_names, skill_utilization_ratio,
    identity_behavior_json, identity_score,
    outcome_class, infra_failure, ci_first_pass, ac_evidence_ratio, tests_executed_ratio,
    handoffs_count, retro_adjustment, raw_score, expected_score, harness_lift,
    model_adj_score, model_fit, fast_path, scored_at, scoring_version
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
    $12, $13, $14,
    $15, $16, $17, $18, $19, $20,
    $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32,
    $33, $34, $35, $36, $37,
    $38, $39, $40, $41, $42, $43,
    $44, $45, $46, $47,
    $48, $49,
    $50, $51, $52, $53, $54, $55, $56, $57, $58, $59, $60, $61, $62, now(), $63
)
ON CONFLICT (task_id) DO UPDATE SET
    issue_id = EXCLUDED.issue_id,
    workspace_id = EXCLUDED.workspace_id,
    agent_id = EXCLUDED.agent_id,
    agent_role = EXCLUDED.agent_role,
    runtime_id = EXCLUDED.runtime_id,
    tier_id = EXCLUDED.tier_id,
    model_id = EXCLUDED.model_id,
    model_quality = EXCLUDED.model_quality,
    warm_session = EXCLUDED.warm_session,
    complexity_tier = EXCLUDED.complexity_tier,
    init_hash = EXCLUDED.init_hash,
    context_manifest_json = EXCLUDED.context_manifest_json,
    digest_bypass_ok = EXCLUDED.digest_bypass_ok,
    queue_wait_sec = EXCLUDED.queue_wait_sec,
    wall_clock_sec = EXCLUDED.wall_clock_sec,
    active_worktime_sec = EXCLUDED.active_worktime_sec,
    time_to_first_output_sec = EXCLUDED.time_to_first_output_sec,
    worktime_ratio = EXCLUDED.worktime_ratio,
    lease_extensions_count = EXCLUDED.lease_extensions_count,
    input_tokens = EXCLUDED.input_tokens,
    output_tokens = EXCLUDED.output_tokens,
    cache_read_tokens = EXCLUDED.cache_read_tokens,
    cache_write_tokens = EXCLUDED.cache_write_tokens,
    cache_hit_ratio = EXCLUDED.cache_hit_ratio,
    effective_tokens = EXCLUDED.effective_tokens,
    cost_usd_est = EXCLUDED.cost_usd_est,
    cost_model = EXCLUDED.cost_model,
    cost_per_complexity = EXCLUDED.cost_per_complexity,
    init_context_tokens = EXCLUDED.init_context_tokens,
    init_budget_ok = EXCLUDED.init_budget_ok,
    context_peak_pct = EXCLUDED.context_peak_pct,
    turns_count = EXCLUDED.turns_count,
    steps_count = EXCLUDED.steps_count,
    turns_ratio = EXCLUDED.turns_ratio,
    compaction_count = EXCLUDED.compaction_count,
    subagent_spawns = EXCLUDED.subagent_spawns,
    tools_used_json = EXCLUDED.tools_used_json,
    mcp_servers_used = EXCLUDED.mcp_servers_used,
    total_tool_calls = EXCLUDED.total_tool_calls,
    tool_error_count = EXCLUDED.tool_error_count,
    tool_error_rate = EXCLUDED.tool_error_rate,
    repeat_tool_loops = EXCLUDED.repeat_tool_loops,
    skills_injected = EXCLUDED.skills_injected,
    skills_loaded = EXCLUDED.skills_loaded,
    skills_loaded_names = EXCLUDED.skills_loaded_names,
    skill_utilization_ratio = EXCLUDED.skill_utilization_ratio,
    identity_behavior_json = EXCLUDED.identity_behavior_json,
    identity_score = EXCLUDED.identity_score,
    outcome_class = EXCLUDED.outcome_class,
    infra_failure = EXCLUDED.infra_failure,
    ci_first_pass = EXCLUDED.ci_first_pass,
    ac_evidence_ratio = EXCLUDED.ac_evidence_ratio,
    tests_executed_ratio = EXCLUDED.tests_executed_ratio,
    handoffs_count = EXCLUDED.handoffs_count,
    retro_adjustment = EXCLUDED.retro_adjustment,
    raw_score = EXCLUDED.raw_score,
    expected_score = EXCLUDED.expected_score,
    harness_lift = EXCLUDED.harness_lift,
    model_adj_score = EXCLUDED.model_adj_score,
    model_fit = EXCLUDED.model_fit,
    fast_path = EXCLUDED.fast_path,
    scored_at = EXCLUDED.scored_at,
    scoring_version = EXCLUDED.scoring_version,
    updated_at = now()
RETURNING id;

-- name: GetMmxRunScoreByTask :one
SELECT id, task_id, issue_id, workspace_id, agent_id, agent_role, runtime_id, tier_id,
    model_id, model_quality, warm_session, complexity_tier,
    init_hash, context_manifest_json, digest_bypass_ok,
    queue_wait_sec, wall_clock_sec, active_worktime_sec, time_to_first_output_sec,
    worktime_ratio, lease_extensions_count,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_hit_ratio,
    effective_tokens, cost_usd_est, cost_model, cost_per_complexity, init_context_tokens,
    init_budget_ok, context_peak_pct,
    turns_count, steps_count, turns_ratio, compaction_count, subagent_spawns,
    tools_used_json, mcp_servers_used, total_tool_calls, tool_error_count, tool_error_rate,
    repeat_tool_loops,
    skills_injected, skills_loaded, skills_loaded_names, skill_utilization_ratio,
    identity_behavior_json, identity_score,
    outcome_class, infra_failure, ci_first_pass, ac_evidence_ratio, tests_executed_ratio,
    handoffs_count, retro_adjustment, raw_score, expected_score, harness_lift,
    model_adj_score, model_fit, fast_path, created_at, updated_at
FROM mmx_run_score
WHERE task_id = $1;

-- name: ListMmxRunScores :many
SELECT id, task_id, issue_id, workspace_id, agent_id, agent_role, runtime_id, tier_id,
    model_id, model_quality, warm_session, complexity_tier,
    init_hash, context_manifest_json, digest_bypass_ok,
    queue_wait_sec, wall_clock_sec, active_worktime_sec, time_to_first_output_sec,
    worktime_ratio, lease_extensions_count,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_hit_ratio,
    effective_tokens, cost_usd_est, cost_model, cost_per_complexity, init_context_tokens,
    init_budget_ok, context_peak_pct,
    turns_count, steps_count, turns_ratio, compaction_count, subagent_spawns,
    tools_used_json, mcp_servers_used, total_tool_calls, tool_error_count, tool_error_rate,
    repeat_tool_loops,
    skills_injected, skills_loaded, skills_loaded_names, skill_utilization_ratio,
    identity_behavior_json, identity_score,
    outcome_class, infra_failure, ci_first_pass, ac_evidence_ratio, tests_executed_ratio,
    handoffs_count, retro_adjustment, raw_score, expected_score, harness_lift,
    model_adj_score, model_fit, fast_path, created_at, updated_at
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = $1
  AND (sqlc.narg('issue_id')::uuid IS NULL OR mmx_run_score.issue_id = sqlc.narg('issue_id')::uuid)
  AND (sqlc.narg('agent_role')::text IS NULL OR mmx_run_score.agent_role = sqlc.narg('agent_role')::text)
  AND (sqlc.narg('complexity_tier')::text IS NULL OR mmx_run_score.complexity_tier = sqlc.narg('complexity_tier')::text)
  AND (sqlc.narg('since')::timestamptz IS NULL OR mmx_run_score.created_at >= sqlc.narg('since')::timestamptz)
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
  AND (sqlc.narg('issue_ids')::uuid[] IS NULL OR mmx_run_score.issue_id = ANY(sqlc.narg('issue_ids')::uuid[]))
  AND (sqlc.narg('task_ids')::uuid[] IS NULL OR mmx_run_score.task_id = ANY(sqlc.narg('task_ids')::uuid[]))
ORDER BY mmx_run_score.created_at DESC
LIMIT sqlc.arg('limit_count')::int;

-- name: RsiRollupCells :many
-- One row per (complexity tier, agent role, quality bucket). The quality bucket
-- is the model's quality Q_m (model_quality holds the integer rating as text):
-- low <= 56, mid 57-68, high >= 69, unrated when there is no rating. Infra
-- failures stay in their cell for counting but add nothing to any sum. Sums are
-- raw integers so callers can add cells together. adjusted_score is raw_score
-- plus the issue's retro_adjustment over scored, non-infra runs. agent_runs
-- counts non-infra runs, cancelled included (M-1278 contract).
SELECT
    COALESCE(NULLIF(complexity_tier, ''), 'unknown')::text AS complexity_tier,
    COALESCE(NULLIF(agent_role, ''), 'unknown')::text AS agent_role,
    (CASE
        WHEN model_quality IS NULL OR model_quality !~ '^[0-9]{1,6}$' THEN 'unrated'
        WHEN model_quality::int <= 56 THEN 'low'
        WHEN model_quality::int <= 68 THEN 'mid'
        ELSE 'high'
    END)::text AS quality_bucket,
    count(*)::bigint AS total_runs,
    count(*) FILTER (WHERE infra_failure)::bigint AS infra_failures,
    count(*) FILTER (WHERE NOT infra_failure)::bigint AS agent_runs,
    count(raw_score) FILTER (WHERE NOT infra_failure)::bigint AS raw_score_n,
    coalesce(sum(raw_score) FILTER (WHERE NOT infra_failure), 0)::bigint AS raw_score_sum,
    count(model_adj_score) FILTER (WHERE NOT infra_failure)::bigint AS model_adj_n,
    coalesce(sum(model_adj_score) FILTER (WHERE NOT infra_failure), 0)::bigint AS model_adj_sum,
    count(raw_score) FILTER (WHERE NOT infra_failure)::bigint AS adjusted_n,
    coalesce(sum(raw_score + COALESCE(retro_adjustment, 0)) FILTER (WHERE NOT infra_failure AND raw_score IS NOT NULL), 0)::bigint AS adjusted_sum
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = $1
  AND mmx_run_score.created_at >= $2
  AND (sqlc.narg('until')::timestamptz IS NULL OR mmx_run_score.created_at < sqlc.narg('until')::timestamptz)
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1, 2, 3
ORDER BY 1, 2, 3;

-- name: SkillToolUsage :many
-- Per-run counts of tools used (tools_used_json keys) and of named skills loaded
-- (skills_loaded_names), one row per (kind, name). A run counts once per name.
SELECT ranked.kind, ranked.name, ranked.runs
FROM (
SELECT u.kind, u.name, count(DISTINCT u.run_id)::bigint AS runs,
    row_number() OVER (PARTITION BY u.kind ORDER BY count(DISTINCT u.run_id) DESC, u.name) AS rn
FROM (
    SELECT 'tool'::text AS kind, k.name AS name, mmx_run_score.id AS run_id
    FROM mmx_run_score
    CROSS JOIN LATERAL jsonb_object_keys(mmx_run_score.tools_used_json) AS k(name)
    WHERE mmx_run_score.workspace_id = $1
      AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
        SELECT 1 FROM issue hidden_issue
        WHERE hidden_issue.id = mmx_run_score.issue_id
          AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
      ))
    UNION ALL
    SELECT 'skill'::text AS kind, s.name AS name, mmx_run_score.id AS run_id
    FROM mmx_run_score
    CROSS JOIN LATERAL unnest(mmx_run_score.skills_loaded_names) AS s(name)
    WHERE mmx_run_score.workspace_id = $1
      AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
        SELECT 1 FROM issue hidden_issue
        WHERE hidden_issue.id = mmx_run_score.issue_id
          AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
      ))
) u
GROUP BY u.kind, u.name
) ranked
WHERE ranked.rn <= 50 /* top 50 per kind: frequent tools cannot push skills out */
ORDER BY ranked.kind, ranked.runs DESC, ranked.name;

-- name: DeleteMmxRunScoresByWorkspace :exec
DELETE FROM mmx_run_score WHERE workspace_id = $1;

-- name: DeleteMmxTaskIntakesByIssueIDs :exec
DELETE FROM mmx_task_intake WHERE issue_id = ANY($1::uuid[]);

-- name: DeleteMmxRunScoresByIssue :exec
DELETE FROM mmx_run_score WHERE issue_id = $1;

-- name: DeleteMmxTaskIntakeByIssue :exec
DELETE FROM mmx_task_intake WHERE issue_id = $1;

-- name: DeleteMmxTaskIntakesByWorkspace :exec
DELETE FROM mmx_task_intake WHERE issue_id IN (SELECT id FROM issue WHERE workspace_id = $1);

-- name: LockSavedMmxTaskIntake :one
-- Intake lock for a saved profile (a manual PUT). The row keeps the tier and
-- budgets it was saved with; only locked_at is stamped. No row returned when no
-- unlocked profile exists, so the caller falls back to the Complexity-derived lock.
UPDATE mmx_task_intake
SET locked_at = now(), updated_at = now()
WHERE issue_id = $1 AND locked_at IS NULL
RETURNING id;

-- name: LockMmxTaskIntakeForIssue :one
-- Intake lock for an issue with no saved profile, run on issue -> in_progress.
-- The caller derives complexity_tier from the Complexity property and passes the
-- budgets for that tier. If a profile appeared concurrently it keeps its tier and
-- budgets and only gets locked_at. An already-locked row returns no row.
INSERT INTO mmx_task_intake (
    issue_id, complexity_tier, complexity_score, scope_repos, scope_layer,
    scope_ac_count, scope_est_files, expected_worktime_min, expected_eff_tokens,
    expected_turns, expected_handoffs, locked_at, source
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, now(), 'auto'
)
ON CONFLICT (issue_id) DO UPDATE SET
    locked_at = now(),
    updated_at = now()
WHERE mmx_task_intake.locked_at IS NULL
RETURNING id, issue_id, complexity_tier, complexity_score, scope_repos, scope_layer,
    scope_ac_count, scope_est_files, expected_worktime_min, expected_eff_tokens,
    expected_turns, expected_handoffs, locked_at, source, created_at, updated_at;

-- name: ListMmxRunScoreCandidates :many
-- Terminal, issue-bound tasks finished at or after :since that have no score
-- row yet. Issueless tasks are excluded here: their rows would have no project
-- to filter visibility by (see M-1278 private-project carry-over).
-- A cancelled task waits until :settle_before so late usage rows are counted.
-- A task that failed to score :max_attempts times leaves the queue.
SELECT t.id AS task_id, t.issue_id, t.agent_id, t.runtime_id, t.status,
    t.error, t.failure_reason, t.created_at, t.dispatched_at, t.started_at,
    t.completed_at, i.workspace_id
FROM agent_task_queue t
JOIN issue i ON i.id = t.issue_id
LEFT JOIN mmx_run_score_failure f ON f.task_id = t.id
WHERE t.status IN ('completed', 'failed', 'cancelled')
  AND t.issue_id IS NOT NULL
  AND t.completed_at >= sqlc.arg('since')::timestamptz
  AND (t.status <> 'cancelled' OR t.completed_at <= sqlc.arg('settle_before')::timestamptz)
  AND (f.task_id IS NULL OR f.attempts < sqlc.arg('max_attempts')::int)
  AND NOT EXISTS (SELECT 1 FROM mmx_run_score s WHERE s.task_id = t.id)
ORDER BY t.completed_at ASC
LIMIT sqlc.arg('max_rows')::int;

-- name: RecordMmxRunScoreFailure :exec
INSERT INTO mmx_run_score_failure (task_id, attempts, last_error, updated_at)
VALUES ($1, 1, $2, now())
ON CONFLICT (task_id) DO UPDATE SET
    attempts = mmx_run_score_failure.attempts + 1,
    last_error = EXCLUDED.last_error,
    updated_at = now();

-- name: GetMmxModelPricingByModel :one
-- Pricing for a model: the highest-rated enabled tier that names it. The cost
-- regime and config come from that tier row, never from the model name.
SELECT cost_model, cost_config FROM model_tier
WHERE workspace_id = $1 AND model = $2 AND enabled
ORDER BY quality DESC NULLS LAST
LIMIT 1;

-- name: InsertMmxRetroEvent :execrows
INSERT INTO mmx_retro_event (workspace_id, issue_id, kind, delta, source_key)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (source_key) DO NOTHING;

-- name: RecomputeMmxRetroAdjustment :exec
-- Cumulative retro adjustment for an issue, clamped to [-30, +10]. It is carried
-- on exactly one row per issue (the latest scored run); every other row of the
-- issue holds 0, so summing retro_adjustment over rows counts it once. Rerun
-- after every retro event and after every run-score upsert. raw_score is never
-- touched.
WITH anchor AS (
    -- Latest scored, non-infra run: a newer cancelled or unscored row must not
    -- swallow the adjustment, or no scored run would carry it.
    SELECT s.task_id FROM mmx_run_score s
    WHERE s.issue_id = sqlc.arg('issue_id')::uuid
      AND s.raw_score IS NOT NULL AND NOT s.infra_failure
    ORDER BY s.created_at DESC LIMIT 1
), adj AS (
    SELECT LEAST(10, GREATEST(-30, COALESCE(SUM(e.delta), 0)))::int AS value
    FROM mmx_retro_event e WHERE e.issue_id = sqlc.arg('issue_id')::uuid
)
UPDATE mmx_run_score m
SET retro_adjustment = CASE
        WHEN m.task_id = (SELECT a.task_id FROM anchor a) THEN (SELECT adj.value FROM adj)
        ELSE 0
    END,
    updated_at = now()
WHERE m.issue_id = sqlc.arg('issue_id')::uuid;

-- name: DeleteMmxRunScoreFailuresByWorkspace :exec
DELETE FROM mmx_run_score_failure
WHERE task_id IN (
    SELECT t.id FROM agent_task_queue t JOIN issue i ON i.id = t.issue_id
    WHERE i.workspace_id = $1
);

-- name: DeleteMmxRunScoreFailuresByIssue :exec
DELETE FROM mmx_run_score_failure
WHERE task_id IN (SELECT t.id FROM agent_task_queue t WHERE t.issue_id = $1);

-- name: DeleteMmxRetroEventsByWorkspace :exec
DELETE FROM mmx_retro_event WHERE workspace_id = $1;

-- name: DeleteMmxRetroEventsByIssue :exec
DELETE FROM mmx_retro_event WHERE issue_id = $1;

-- name: GetMmxTaskUsageTotals :one
SELECT COALESCE(SUM(input_tokens), 0)::bigint AS input_tokens,
    COALESCE(SUM(output_tokens), 0)::bigint AS output_tokens,
    COALESCE(SUM(cache_read_tokens), 0)::bigint AS cache_read_tokens,
    COALESCE(SUM(cache_write_tokens), 0)::bigint AS cache_write_tokens,
    COALESCE(SUM(cost_usd_ticks), 0)::bigint AS cost_usd_ticks,
    COUNT(cost_usd_ticks)::bigint AS priced_rows,
    COUNT(*)::bigint AS usage_rows,
    COALESCE((
        SELECT u.model FROM task_usage u WHERE u.task_id = $1
        ORDER BY (u.input_tokens + u.output_tokens) DESC, u.model LIMIT 1
    ), '')::text AS model
FROM task_usage
WHERE task_id = $1;

-- name: GetMmxTaskMessageStats :one
SELECT COUNT(*)::bigint AS total_messages,
    COUNT(*) FILTER (WHERE type = 'text')::bigint AS text_messages,
    COUNT(*) FILTER (WHERE type = 'tool-use')::bigint AS tool_calls,
    MIN(created_at) FILTER (WHERE type IN ('text', 'thinking', 'tool-use'))::timestamptz AS first_output_at
FROM task_message
WHERE task_id = $1;

-- name: ListMmxTaskToolUseCounts :many
SELECT COALESCE(tool, '')::text AS tool, COUNT(*)::bigint AS calls
FROM task_message
WHERE task_id = $1 AND type = 'tool-use'
GROUP BY tool
ORDER BY tool;

-- name: ListMmxTaskSkillToolInputs :many
SELECT input
FROM task_message
WHERE task_id = $1
  AND type = 'tool-use'
  AND tool = 'Skill'
  AND input IS NOT NULL
ORDER BY seq ASC;

-- name: GetMmxTaskStepStats :one
SELECT COUNT(DISTINCT step_index)::bigint AS turns,
    COUNT(*) FILTER (WHERE event_kind = 'compaction')::bigint AS compactions,
    COUNT(*)::bigint AS step_rows
FROM task_step_telemetry
WHERE task_id = $1;

-- name: GetMmxModelQualityByModel :one
-- Q_m for a model name. Several tiers can name one model; the highest rated
-- quality wins so the expected-score baseline never under-states the model.
SELECT quality FROM model_tier
WHERE workspace_id = $1 AND model = $2 AND enabled AND quality IS NOT NULL
ORDER BY quality DESC
LIMIT 1;
