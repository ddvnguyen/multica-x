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
    tools_used_json, mcp_servers_used, mcp_servers_attached, total_tool_calls, tool_error_count, tool_error_rate,
    repeat_tool_loops,
    skills_injected, skills_loaded, skill_utilization_ratio,
    skills_injected_names, skills_loaded_names,
    l5_tokens,
    identity_behavior_json, identity_score,
    outcome_class, infra_failure, ci_first_pass, ac_evidence_ratio, tests_executed_ratio,
    handoffs_count, retro_adjustment, raw_score, expected_score, harness_lift,
    model_adj_score, model_fit, fast_path, scored_at, scoring_version
) VALUES (
    sqlc.arg('task_id'), sqlc.arg('issue_id'), sqlc.arg('workspace_id'), sqlc.arg('agent_id'),
    sqlc.arg('agent_role'), sqlc.arg('runtime_id'), sqlc.arg('tier_id'),
    sqlc.arg('model_id'), sqlc.arg('model_quality'), sqlc.arg('warm_session'), sqlc.arg('complexity_tier'),
    sqlc.arg('init_hash'), sqlc.arg('context_manifest_json'), sqlc.arg('digest_bypass_ok'),
    sqlc.arg('queue_wait_sec'), sqlc.arg('wall_clock_sec'), sqlc.arg('active_worktime_sec'), sqlc.arg('time_to_first_output_sec'),
    sqlc.arg('worktime_ratio'), sqlc.arg('lease_extensions_count'),
    sqlc.arg('input_tokens'), sqlc.arg('output_tokens'), sqlc.arg('cache_read_tokens'), sqlc.arg('cache_write_tokens'), sqlc.arg('cache_hit_ratio'),
    sqlc.arg('effective_tokens'), sqlc.arg('cost_usd_est'), sqlc.arg('cost_model'), sqlc.arg('cost_per_complexity'), sqlc.arg('init_context_tokens'),
    sqlc.arg('init_budget_ok'), sqlc.arg('context_peak_pct'),
    sqlc.arg('turns_count'), sqlc.arg('steps_count'), sqlc.arg('turns_ratio'), sqlc.arg('compaction_count'), sqlc.arg('subagent_spawns'),
    sqlc.arg('tools_used_json'), sqlc.arg('mcp_servers_used'), sqlc.arg('mcp_servers_attached'), sqlc.arg('total_tool_calls'), sqlc.arg('tool_error_count'), sqlc.arg('tool_error_rate'),
    sqlc.arg('repeat_tool_loops'),
    sqlc.arg('skills_injected'), sqlc.arg('skills_loaded'), sqlc.arg('skill_utilization_ratio'),
    sqlc.arg('skills_injected_names'), sqlc.arg('skills_loaded_names'),
    sqlc.arg('l5_tokens'),
    sqlc.arg('identity_behavior_json'), sqlc.arg('identity_score'),
    sqlc.arg('outcome_class'), sqlc.arg('infra_failure'), sqlc.arg('ci_first_pass'), sqlc.arg('ac_evidence_ratio'), sqlc.arg('tests_executed_ratio'),
    sqlc.arg('handoffs_count'), sqlc.arg('retro_adjustment'), sqlc.arg('raw_score'), sqlc.arg('expected_score'), sqlc.arg('harness_lift'),
    sqlc.arg('model_adj_score'), sqlc.arg('model_fit'), sqlc.arg('fast_path'), now(), sqlc.arg('scoring_version')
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
    mcp_servers_attached = EXCLUDED.mcp_servers_attached,
    total_tool_calls = EXCLUDED.total_tool_calls,
    tool_error_count = EXCLUDED.tool_error_count,
    tool_error_rate = EXCLUDED.tool_error_rate,
    repeat_tool_loops = EXCLUDED.repeat_tool_loops,
    skills_injected = EXCLUDED.skills_injected,
    skills_loaded = EXCLUDED.skills_loaded,
    skill_utilization_ratio = EXCLUDED.skill_utilization_ratio,
    skills_injected_names = EXCLUDED.skills_injected_names,
    skills_loaded_names = EXCLUDED.skills_loaded_names,
    l5_tokens = EXCLUDED.l5_tokens,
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
    tools_used_json, mcp_servers_used, mcp_servers_attached, total_tool_calls, tool_error_count, tool_error_rate,
    repeat_tool_loops,
    skills_injected, skills_loaded, skill_utilization_ratio,
    skills_injected_names, skills_loaded_names,
    l5_tokens,
    identity_behavior_json, identity_score,
    outcome_class, infra_failure, ci_first_pass, ac_evidence_ratio, tests_executed_ratio,
    handoffs_count, retro_adjustment, raw_score, expected_score, harness_lift,
    model_adj_score, model_fit, fast_path, created_at, updated_at, scored_at, scoring_version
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
    tools_used_json, mcp_servers_used, mcp_servers_attached, total_tool_calls, tool_error_count, tool_error_rate,
    repeat_tool_loops,
    skills_injected, skills_loaded, skill_utilization_ratio,
    skills_injected_names, skills_loaded_names,
    l5_tokens,
    identity_behavior_json, identity_score,
    outcome_class, infra_failure, ci_first_pass, ac_evidence_ratio, tests_executed_ratio,
    handoffs_count, retro_adjustment, raw_score, expected_score, harness_lift,
    model_adj_score, model_fit, fast_path, created_at, updated_at, scored_at, scoring_version
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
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

-- name: RsiCellStats :many
SELECT
    COALESCE(complexity_tier, '')::text AS complexity_tier,
    COALESCE(agent_role, '')::text AS agent_role,
    CASE
        WHEN model_quality IS NULL OR model_quality = '' THEN 'unknown'
        WHEN model_quality ~ '^[0-9]+(\.[0-9]+)?$' AND model_quality::double precision <= 56 THEN 'low'
        WHEN model_quality ~ '^[0-9]+(\.[0-9]+)?$' AND model_quality::double precision <= 68 THEN 'mid'
        WHEN model_quality ~ '^[0-9]+(\.[0-9]+)?$' THEN 'high'
        ELSE 'unknown'
    END::text AS quality_bucket,
    count(*)::bigint AS runs,
    count(*) FILTER (WHERE infra_failure)::bigint AS infra_failures,
    count(*) FILTER (WHERE NOT infra_failure AND outcome_class = 'agent_failure')::bigint AS agent_failures,
    count(*) FILTER (WHERE fast_path)::bigint AS fast_path_runs,
    COALESCE(sum(raw_score) FILTER (WHERE NOT infra_failure AND raw_score IS NOT NULL), 0)::double precision AS raw_sum,
    count(raw_score) FILTER (WHERE NOT infra_failure)::bigint AS raw_n,
    COALESCE(sum(harness_lift) FILTER (WHERE NOT infra_failure AND harness_lift IS NOT NULL), 0)::double precision AS lift_sum,
    count(harness_lift) FILTER (WHERE NOT infra_failure)::bigint AS lift_n,
    COALESCE(sum(LEAST(100, GREATEST(0, raw_score + retro_adjustment))) FILTER (WHERE NOT infra_failure AND raw_score IS NOT NULL), 0)::double precision AS adjusted_sum,
    count(raw_score) FILTER (WHERE NOT infra_failure)::bigint AS adjusted_n,
    COALESCE(sum(worktime_ratio) FILTER (WHERE NOT infra_failure AND worktime_ratio IS NOT NULL), 0)::double precision AS worktime_ratio_sum,
    count(worktime_ratio) FILTER (WHERE NOT infra_failure)::bigint AS worktime_ratio_n,
    COALESCE(sum(cost_per_complexity) FILTER (WHERE NOT infra_failure AND cost_per_complexity IS NOT NULL), 0)::double precision AS cost_per_complexity_sum,
    count(cost_per_complexity) FILTER (WHERE NOT infra_failure)::bigint AS cost_per_complexity_n,
    COALESCE(sum(turns_ratio) FILTER (WHERE NOT infra_failure AND turns_ratio IS NOT NULL), 0)::double precision AS turns_ratio_sum,
    count(turns_ratio) FILTER (WHERE NOT infra_failure)::bigint AS turns_ratio_n,
    COALESCE(sum(identity_score) FILTER (WHERE NOT infra_failure AND identity_score IS NOT NULL), 0)::double precision AS identity_score_sum,
    count(identity_score) FILTER (WHERE NOT infra_failure)::bigint AS identity_score_n,
    COALESCE(sum(CASE WHEN ci_first_pass THEN 1 ELSE 0 END) FILTER (WHERE NOT infra_failure AND ci_first_pass IS NOT NULL), 0)::double precision AS first_pass_clean_sum,
    count(ci_first_pass) FILTER (WHERE NOT infra_failure)::bigint AS first_pass_clean_n
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1, 2, 3
ORDER BY 1, 2, 3;

-- name: RsiBottomRuns :many
SELECT task_id, issue_id, harness_lift
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND NOT infra_failure
  AND harness_lift IS NOT NULL
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
ORDER BY harness_lift ASC, created_at DESC
LIMIT 3;

-- name: RsiInjectedSkillsByRole :many
SELECT COALESCE(agent_role, '')::text AS agent_role,
    unnest(skills_injected_names)::text AS name,
    count(*)::bigint AS runs
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND skills_injected_names IS NOT NULL
  AND NOT infra_failure
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1, 2
ORDER BY 1, 3 DESC, 2;

-- name: RsiLoadedSkillsByRole :many
SELECT COALESCE(agent_role, '')::text AS agent_role,
    unnest(skills_loaded_names)::text AS name,
    count(*)::bigint AS runs
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND skills_loaded_names IS NOT NULL
  AND NOT infra_failure
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1, 2
ORDER BY 1, 3 DESC, 2;

-- name: RsiAttachedMCPByRole :many
SELECT COALESCE(agent_role, '')::text AS agent_role,
    unnest(mcp_servers_attached)::text AS name,
    count(*)::bigint AS runs
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND mcp_servers_attached IS NOT NULL
  AND NOT infra_failure
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1, 2
ORDER BY 1, 3 DESC, 2;

-- name: RsiUsedMCPByRole :many
SELECT COALESCE(agent_role, '')::text AS agent_role,
    unnest(mcp_servers_used)::text AS name,
    count(*)::bigint AS runs
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND mcp_servers_used IS NOT NULL
  AND NOT infra_failure
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1, 2
ORDER BY 1, 3 DESC, 2;

-- name: RsiContextCells :many
SELECT
    COALESCE(model_id, '')::text AS model_id,
    COALESCE(agent_role, '')::text AS agent_role,
    CASE
        WHEN init_context_tokens IS NULL THEN 'unknown'
        WHEN init_context_tokens < 4096 THEN '0-4k'
        WHEN init_context_tokens < 16384 THEN '4k-16k'
        WHEN init_context_tokens < 65536 THEN '16k-64k'
        ELSE '64k+'
    END::text AS init_context_bucket,
    CASE
        WHEN l5_tokens IS NULL THEN 'unknown'
        WHEN l5_tokens < 1024 THEN '0-1k'
        WHEN l5_tokens < 4096 THEN '1k-4k'
        WHEN l5_tokens < 16384 THEN '4k-16k'
        ELSE '16k+'
    END::text AS l5_tokens_bucket,
    COALESCE(sum(harness_lift) FILTER (WHERE NOT infra_failure AND harness_lift IS NOT NULL), 0)::double precision AS lift_sum,
    count(harness_lift) FILTER (WHERE NOT infra_failure)::bigint AS lift_n
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1, 2, 3, 4
ORDER BY 1, 2, 3, 4;

-- name: RsiDigestBypass :one
SELECT
    COALESCE(sum(CASE WHEN digest_bypass_ok THEN 1 ELSE 0 END) FILTER (WHERE digest_bypass_ok IS NOT NULL), 0)::bigint AS bypass_sum,
    count(digest_bypass_ok)::bigint AS checked_n
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND NOT infra_failure
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ));

-- name: RsiViolationTagCounts :many
SELECT tag, count(*)::bigint AS count
FROM mmx_run_score,
    LATERAL jsonb_array_elements_text(COALESCE(identity_behavior_json->'tags', '[]'::jsonb)) AS tag
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND NOT infra_failure
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY tag
ORDER BY tag;

-- name: RsiIdentityCheckCounts :one
SELECT
    count(*) FILTER (WHERE identity_behavior_json ? 'comment_budget_ok' AND identity_behavior_json->'comment_budget_ok' <> 'null'::jsonb)::bigint AS comment_budget_checked,
    count(*) FILTER (WHERE identity_behavior_json ? 'handoff_discipline_ok' AND identity_behavior_json->'handoff_discipline_ok' <> 'null'::jsonb)::bigint AS handoff_discipline_checked,
    count(*) FILTER (WHERE identity_behavior_json ? 'turn_end_legal' AND identity_behavior_json->'turn_end_legal' <> 'null'::jsonb)::bigint AS turn_end_legal_checked,
    count(*) FILTER (WHERE identity_behavior_json ? 'role_boundary_ok' AND identity_behavior_json->'role_boundary_ok' <> 'null'::jsonb)::bigint AS role_boundary_checked,
    count(*) FILTER (WHERE identity_behavior_json ? 'own_it_10m_ok' AND identity_behavior_json->'own_it_10m_ok' <> 'null'::jsonb)::bigint AS own_it_10m_checked
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
  AND mmx_run_score.created_at >= sqlc.arg('since')::timestamptz
  AND mmx_run_score.created_at < sqlc.arg('until')::timestamptz
  AND NOT infra_failure
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ));

-- name: RsiActiveWipByRole :many
SELECT COALESCE(a.role, '')::text AS agent_role, count(*)::bigint AS wip
FROM issue i
JOIN agent a ON a.id = i.assignee_id AND i.assignee_type = 'agent'
WHERE i.workspace_id = sqlc.arg('workspace_id')::uuid
  AND i.status = 'in_progress'
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = i.id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1
ORDER BY 1;

-- name: SkillToolUsage :many
SELECT
    'tool'::text AS kind,
    (jsonb_object_keys(tools_used_json)) AS name,
    count(*)::bigint AS runs
FROM mmx_run_score
WHERE mmx_run_score.workspace_id = $1
  AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
    SELECT 1 FROM issue hidden_issue
    WHERE hidden_issue.id = mmx_run_score.issue_id
      AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
  ))
GROUP BY 1, 2
ORDER BY runs DESC
LIMIT 50;

-- name: SkillNameUsage :many
SELECT name, sum(injected)::bigint AS injected_runs, sum(loaded)::bigint AS loaded_runs
FROM (
    SELECT unnest(skills_injected_names)::text AS name, 1 AS injected, 0 AS loaded
    FROM mmx_run_score
    WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
      AND skills_injected_names IS NOT NULL
      AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
        SELECT 1 FROM issue hidden_issue
        WHERE hidden_issue.id = mmx_run_score.issue_id
          AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
      ))
    UNION ALL
    SELECT unnest(skills_loaded_names)::text AS name, 0 AS injected, 1 AS loaded
    FROM mmx_run_score
    WHERE mmx_run_score.workspace_id = sqlc.arg('workspace_id')::uuid
      AND skills_loaded_names IS NOT NULL
      AND (sqlc.narg('hidden_project_ids')::uuid[] IS NULL OR NOT EXISTS (
        SELECT 1 FROM issue hidden_issue
        WHERE hidden_issue.id = mmx_run_score.issue_id
          AND COALESCE(hidden_issue.project_id, '00000000-0000-0000-0000-000000000000'::uuid) = ANY(sqlc.narg('hidden_project_ids')::uuid[])
      ))
) x
GROUP BY name
ORDER BY loaded_runs DESC, injected_runs DESC, name
LIMIT 100;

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

-- name: DeleteMmxRetroEventsByIssue :exec
DELETE FROM mmx_retro_event WHERE issue_id = $1;

-- name: DeleteMmxRetroEventsByWorkspace :exec
DELETE FROM mmx_retro_event WHERE workspace_id = $1;

-- name: DeleteMmxRunScoreFailuresByIssue :exec
DELETE FROM mmx_run_score_failure WHERE issue_id = $1;

-- name: DeleteMmxRunScoreFailuresByWorkspace :exec
DELETE FROM mmx_run_score_failure WHERE workspace_id = $1;

-- name: LockMmxTaskIntakeForIssue :one
-- M-1279 intake lock, run on issue -> in_progress. Only an existing intake row
-- is locked; its values are kept as saved. locked_at is set once and never moved.
UPDATE mmx_task_intake
SET locked_at = COALESCE(locked_at, now()), updated_at = now()
WHERE issue_id = $1
RETURNING *;

-- name: ListMmxRunScoreCandidates :many
-- Terminal, issue-bound tasks finished at or after :since that have no score
-- row yet. Cancelled tasks wait out a settle delay so late usage rows are
-- counted; tasks parked by mmx_run_score_failure (attempts >= 3) are skipped
-- so permanently failing rows cannot starve newer candidates.
SELECT t.id AS task_id, t.issue_id, t.agent_id, t.runtime_id, t.status,
    t.error, t.failure_reason, t.created_at, t.dispatched_at, t.started_at,
    t.completed_at, t.tier_id, t.tier_member_id, t.model_override, i.workspace_id
FROM agent_task_queue t
JOIN issue i ON i.id = t.issue_id
WHERE t.status IN ('completed', 'failed', 'cancelled')
  AND t.issue_id IS NOT NULL
  AND t.completed_at >= sqlc.arg('since')::timestamptz
  AND (t.status <> 'cancelled' OR t.completed_at <= sqlc.arg('cancelled_before')::timestamptz)
  AND NOT EXISTS (SELECT 1 FROM mmx_run_score s WHERE s.task_id = t.id)
  AND NOT EXISTS (
      SELECT 1 FROM mmx_run_score_failure f
      WHERE f.task_id = t.id AND f.attempts >= 3
  )
ORDER BY t.completed_at ASC
LIMIT sqlc.arg('max_rows')::int;

-- name: RecordMmxRunScoreFailure :one
INSERT INTO mmx_run_score_failure (task_id, workspace_id, issue_id, attempts, last_error, last_failed_at)
VALUES (sqlc.arg('task_id')::uuid, sqlc.arg('workspace_id')::uuid, sqlc.narg('issue_id')::uuid,
    1, sqlc.arg('last_error')::text, now())
ON CONFLICT (task_id) DO UPDATE SET
    attempts = mmx_run_score_failure.attempts + 1,
    last_error = EXCLUDED.last_error,
    last_failed_at = now()
RETURNING attempts;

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

-- name: ListMmxTaskSkillMessages :many
SELECT COALESCE(tool, '')::text AS tool,
    COALESCE(input::text, '')::text AS input,
    COALESCE(content, '')::text AS content
FROM task_message
WHERE task_id = $1 AND type = 'tool-use'
ORDER BY seq;

-- name: GetMmxTaskLastMessage :one
SELECT COALESCE(type, '')::text AS type, COALESCE(tool, '')::text AS tool
FROM task_message
WHERE task_id = $1
ORDER BY seq DESC, created_at DESC
LIMIT 1;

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

-- name: GetMmxTaskTierCost :one
SELECT model, cost_model, cost_config, quality
FROM model_tier
WHERE id = sqlc.arg('id')::uuid AND workspace_id = sqlc.arg('workspace_id')::uuid;

-- name: GetMmxTaskSessionLease :one
SELECT started_at, expires_at, task_count, active_seconds, credit_cost_usd
FROM tier_session_lease
WHERE tier_member_id = sqlc.arg('tier_member_id')::uuid
  AND model = sqlc.arg('model')::text
  AND started_at <= sqlc.arg('at')::timestamptz
  AND expires_at > sqlc.arg('at')::timestamptz
ORDER BY expires_at DESC
LIMIT 1;

-- name: GetMmxRuntimeHostTelemetry :one
SELECT COALESCE(host_telemetry, '{}'::jsonb)::text AS host_telemetry
FROM agent_runtime
WHERE id = $1;

-- name: GetMmxRetroDeltaByIssue :one
SELECT COALESCE(SUM(delta), 0)::integer AS delta
FROM mmx_retro_event
WHERE issue_id = $1;

-- name: InsertMmxRetroEvent :one
INSERT INTO mmx_retro_event (workspace_id, issue_id, source_event_key, kind, delta)
VALUES (sqlc.arg('workspace_id')::uuid, sqlc.arg('issue_id')::uuid,
    sqlc.arg('source_event_key')::text, sqlc.arg('kind')::text, sqlc.arg('delta')::integer)
ON CONFLICT (source_event_key) DO NOTHING
RETURNING id;

-- name: UpdateMmxRunScoreRetroByIssue :exec
UPDATE mmx_run_score
SET retro_adjustment = sqlc.arg('retro_adjustment')::integer, updated_at = now()
WHERE issue_id = sqlc.arg('issue_id')::uuid;

-- name: GetMmxTaskAgentComments :one
SELECT count(*)::bigint AS comment_count,
    COALESCE(max(length(content) - length(replace(content, E'\n', '')) + 1), 0)::bigint AS max_lines
FROM comment
WHERE issue_id = sqlc.arg('issue_id')::uuid
  AND author_type = 'agent'
  AND author_id = sqlc.arg('agent_id')::uuid
  AND created_at >= sqlc.arg('started_at')::timestamptz
  AND created_at <= sqlc.arg('completed_at')::timestamptz;

-- name: CountMmxTaskHandoffs :one
SELECT count(DISTINCT t2.agent_id)::bigint AS handoffs
FROM agent_task_queue t2
WHERE t2.issue_id = sqlc.arg('issue_id')::uuid
  AND t2.id <> sqlc.arg('task_id')::uuid
  AND t2.agent_id <> sqlc.arg('agent_id')::uuid
  AND t2.created_at >= sqlc.arg('started_at')::timestamptz
  AND t2.created_at <= sqlc.arg('completed_at')::timestamptz;

-- name: MmxEngineerSetDoneInWindow :one
SELECT EXISTS (
    SELECT 1 FROM activity_log
    WHERE issue_id = sqlc.arg('issue_id')::uuid
      AND action = 'status_changed'
      AND details->>'to' = 'done'
      AND actor_type = 'agent'
      AND actor_id = sqlc.arg('agent_id')::uuid
      AND created_at >= sqlc.arg('started_at')::timestamptz
      AND created_at <= sqlc.arg('completed_at')::timestamptz
)::boolean AS found;

-- name: MmxPRLinkedInWindow :one
SELECT EXISTS (
    SELECT 1 FROM issue_pull_request
    WHERE issue_id = sqlc.arg('issue_id')::uuid
      AND linked_at >= sqlc.arg('started_at')::timestamptz
      AND linked_at <= sqlc.arg('completed_at')::timestamptz
)::boolean AS found;

-- name: MmxArchitectHandoffToEngineerInWindow :one
SELECT EXISTS (
    SELECT 1 FROM activity_log al
    JOIN agent a ON a.id::text = al.details->>'to_id'
    WHERE al.issue_id = sqlc.arg('issue_id')::uuid
      AND al.action = 'assignee_changed'
      AND al.actor_type = 'agent'
      AND al.actor_id = sqlc.arg('agent_id')::uuid
      AND al.details->>'to_type' = 'agent'
      AND a.role = 'engineer'
      AND al.created_at >= sqlc.arg('started_at')::timestamptz
      AND al.created_at <= sqlc.arg('completed_at')::timestamptz
)::boolean AS found;

-- name: GetMmxPRByNumberForReview :one
SELECT id, workspace_id
FROM github_pull_request
WHERE workspace_id = sqlc.arg('workspace_id')::uuid
  AND repo_owner = sqlc.arg('repo_owner')::text
  AND repo_name = sqlc.arg('repo_name')::text
  AND pr_number = sqlc.arg('pr_number')::integer;
