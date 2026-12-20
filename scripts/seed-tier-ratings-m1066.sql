-- Operator-run, workspace-scoped baseline ratings and warm-resume bursts.
--
-- The eight tiers named here were enabled without a measured quality value,
-- so the fresh ladder treated them as unrated (the low default) and fell
-- through on every turn. These are conservative operator baselines aligned
-- with the already-rated tiers; they are not evaluation measurements.
-- hour_quota members keep resume_concurrency = 0: one paid session per
-- (member, model) window is the invariant enforced by ClampHourQuotaSlots.
--
-- Usage (from the repository root, against the target workspace database):
--   psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 \
--     -v workspace_id='<workspace-uuid>' -v apply=false \
--     -f scripts/seed-tier-ratings-m1066.sql > tier-ratings-snapshot.tsv
-- Review the snapshot, then repeat with -v apply=true -v snapshot_reviewed=true.

\set ON_ERROR_STOP on
\if :{?workspace_id}
\else
  \echo 'workspace_id is required'
  \quit 2
\endif
\if :{?apply}
\else
  \set apply false
\endif
\if :{?snapshot_reviewed}
\else
  \set snapshot_reviewed false
\endif
\if :apply
  \if :snapshot_reviewed
  \else
    \echo 'snapshot_reviewed=true is required before apply=true'
    \quit 3
  \endif
\endif

BEGIN;
SELECT set_config('m1066.workspace_id', :'workspace_id', true);

CREATE TEMP TABLE m1066_tier_quality (name text PRIMARY KEY, quality integer NOT NULL) ON COMMIT DROP;
INSERT INTO m1066_tier_quality (name, quality) VALUES
    ('muse-ember', 60),
    ('freebuff-solar', 64),
    ('freebuff-beam', 60),
    ('freebuff-solar-mini', 56),
    ('dsh-hy4-flash', 58),
    ('dsh-opencode-beam', 56),
    ('local-qwen4', 52),
    ('go-free-support', 50);

CREATE TEMP TABLE m1066_member_burst (
    tier_name text NOT NULL, model text NOT NULL, resume_concurrency integer NOT NULL
) ON COMMIT DROP;
INSERT INTO m1066_member_burst (tier_name, model, resume_concurrency) VALUES
    ('muse-ember', 'dsh-opencode-go/muse-ember-1.1', 2),
    ('local-qwen4', 'basalt/qwen4-35b-a3b', 1),
    ('go-beam', 'opencode-go/beam-contributor', 1),
    ('deepseek-flash-free', 'opencode/deepseek-v4.1-flash-free', 1),
    ('deepseek-flash-free', 'deepseek-v4.1-flash', 1),
    ('dsh-hy4-flash', 'dsh-opencode-go/hy4-flash', 2),
    ('dsh-opencode-beam', 'dsh-opencode-go/beam-contributor', 1),
    ('go-free-support', 'opencode/seaglass-alpha-free', 1),
    ('go-free-support', 'opencode-go/iceman-contributor-free', 1);

-- Preflight: every named tier and member must exist exactly once in this
-- workspace before any write. A renamed tier aborts the apply instead of
-- silently leaving it unrated.
DO $preflight$
DECLARE missing text;
BEGIN
    SELECT string_agg(q.name, ', ') INTO missing
    FROM m1066_tier_quality q
    WHERE (SELECT count(*) FROM model_tier t
           WHERE t.workspace_id = current_setting('m1066.workspace_id')::uuid
             AND t.name = q.name AND t.enabled) <> 1;
    IF missing IS NOT NULL THEN
        RAISE EXCEPTION 'missing or ambiguous enabled tiers: %', missing;
    END IF;
    SELECT string_agg(b.tier_name || '/' || b.model, ', ') INTO missing
    FROM m1066_member_burst b
    WHERE (SELECT count(*) FROM model_tier_member m
             JOIN model_tier t ON t.id = m.tier_id
           WHERE t.workspace_id = current_setting('m1066.workspace_id')::uuid
             AND t.name = b.tier_name AND m.model = b.model AND m.enabled) <> 1;
    IF missing IS NOT NULL THEN
        RAISE EXCEPTION 'missing or ambiguous enabled members: %', missing;
    END IF;
END
$preflight$;

SELECT t.name AS tier, t.quality AS before_quality, q.quality AS target_quality
FROM model_tier t JOIN m1066_tier_quality q ON q.name = t.name
WHERE t.workspace_id = current_setting('m1066.workspace_id')::uuid AND t.enabled
ORDER BY t.name;

SELECT t.name AS tier, m.model, m.provider_slots, m.resume_concurrency AS before_burst,
       b.resume_concurrency AS target_burst
FROM model_tier_member m
JOIN model_tier t ON t.id = m.tier_id
JOIN m1066_member_burst b ON b.tier_name = t.name AND b.model = m.model
WHERE t.workspace_id = current_setting('m1066.workspace_id')::uuid AND m.enabled
ORDER BY t.name, m.model;

\if :apply
  UPDATE model_tier t SET quality = q.quality
  FROM m1066_tier_quality q
  WHERE t.workspace_id = current_setting('m1066.workspace_id')::uuid
    AND t.name = q.name AND t.enabled;

  UPDATE model_tier_member m SET resume_concurrency = b.resume_concurrency
  FROM m1066_member_burst b
  JOIN model_tier t ON t.name = b.tier_name AND t.enabled
    AND t.workspace_id = current_setting('m1066.workspace_id')::uuid
  WHERE m.tier_id = t.id AND m.model = b.model AND m.enabled;

  -- Postcondition: no enabled rated tier is unrated and no paid hour keeps
  -- burst slots. Any violation aborts the transaction.
  DO $verify$
  DECLARE bad text;
  BEGIN
    SELECT string_agg(name, ', ') INTO bad
    FROM model_tier
    WHERE workspace_id = current_setting('m1066.workspace_id')::uuid
      AND enabled AND quality IS NULL;
    IF bad IS NOT NULL THEN
      RAISE EXCEPTION 'enabled tiers still unrated: %', bad;
    END IF;
    SELECT string_agg(t.name || '/' || m.model, ', ') INTO bad
    FROM model_tier_member m JOIN model_tier t ON t.id = m.tier_id
    WHERE t.workspace_id = current_setting('m1066.workspace_id')::uuid
      AND m.enabled AND t.cost_model = 'hour_quota' AND m.resume_concurrency <> 0;
    IF bad IS NOT NULL THEN
      RAISE EXCEPTION 'hour_quota members with burst slots: %', bad;
    END IF;
  END
  $verify$;
\endif

COMMIT;
