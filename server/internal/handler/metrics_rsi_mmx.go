package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// maxMmxRunScoreListLimit caps the run-scores list page size (M-1278).
const maxMmxRunScoreListLimit = 100

// maxMmxMetricsWindow caps the query window for rollup and skill-tool usage endpoints (M-1350).
const maxMmxMetricsWindow = 90 * 24 * time.Hour

func parseMmxMetricsWindow(r *http.Request, defaultLookback time.Duration) (time.Time, pgtype.Timestamptz, error) {
	since := time.Now().Add(-defaultLookback)
	if v := r.URL.Query().Get("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			since = t
		}
	}
	until := pgtype.Timestamptz{}
	if v := r.URL.Query().Get("until"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			until = pgtype.Timestamptz{Time: t, Valid: true}
		}
	}
	end := time.Now()
	if until.Valid {
		end = until.Time
		if until.Time.Before(since) {
			return time.Time{}, pgtype.Timestamptz{}, errors.New("until must be after since")
		}
	}
	if end.Sub(since) > maxMmxMetricsWindow {
		return time.Time{}, pgtype.Timestamptz{}, errors.New("time window must not exceed 90 days")
	}
	return since, until, nil
}

// RegisterMmxRunScoringRoutes registers M-1240 routes on a workspace router.
func (h *Handler) RegisterMmxRunScoringRoutes(r chi.Router) {
	r.With(h.RequireMmxRunScoring).Get("/issues/{issueId}/intake", h.getMmxTaskIntake)
	r.With(h.RequireMmxRunScoring).Put("/issues/{issueId}/intake", h.putMmxTaskIntake)
	r.With(h.RequireMmxRunScoring).Get("/metrics/rsi-rollup", h.rsiRollup)
	r.With(h.RequireMmxRunScoring).Get("/metrics/run-scores", h.listMmxRunScores)
	r.With(h.RequireMmxRunScoring).Get("/metrics/skill-tool-usage", h.skillToolUsage)
}

type intakeRequest struct {
	ComplexityTier string   `json:"complexity_tier"`
	Complexity     int      `json:"complexity"`
	ScopeEstFiles  int      `json:"scope_est_files"`
	ScopeACCount   int      `json:"scope_ac_count"`
	ScopeLayer     string   `json:"scope_layer"`
	ScopeRepos     []string `json:"scope_repos"`
}

func (h *Handler) getMmxTaskIntake(w http.ResponseWriter, r *http.Request) {
	// loadIssueForUser resolves the workspace from the request context,
	// accepts issue UUIDs and human identifiers (e.g. "M-1278"), and 404s
	// anything the caller cannot see — including cross-workspace ids.
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "issueId"))
	if !ok {
		return
	}
	row, err := h.Queries.GetMmxTaskIntakeByIssue(r.Context(), issue.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, "intake not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issue_id":              uuidToString(row.IssueID),
		"complexity_tier":       nullableText(row.ComplexityTier),
		"complexity_score":      nullableFloat8(row.ComplexityScore),
		"scope_repos":           row.ScopeRepos,
		"scope_layer":           row.ScopeLayer,
		"scope_ac_count":        nullableInt4(row.ScopeAcCount),
		"scope_est_files":       nullableInt4(row.ScopeEstFiles),
		"expected_worktime_min": nullableFloat8(row.ExpectedWorktimeMin),
		"expected_eff_tokens":   nullableInt8(row.ExpectedEffTokens),
		"expected_turns":        nullableInt4(row.ExpectedTurns),
		"expected_handoffs":     nullableInt4(row.ExpectedHandoffs),
		"locked_at":             timestamptzString(row.LockedAt),
		"source":                row.Source,
	})
}

func (h *Handler) putMmxTaskIntake(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "issueId"))
	if !ok {
		return
	}
	issueID := issue.ID
	var req intakeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	// M-1278: validate tier/complexity inputs instead of silently coercing
	// garbage (unknown tier string, complexity 7) into a default.
	if req.Complexity != 0 && (req.Complexity < 1 || req.Complexity > 5) {
		writeError(w, http.StatusBadRequest, "complexity must be between 1 and 5")
		return
	}
	tier := req.ComplexityTier
	if tier != "" {
		switch tier {
		case "C1", "C2", "C3", "C4", "C5":
		default:
			writeError(w, http.StatusBadRequest, "complexity_tier must be one of C1, C2, C3, C4, C5")
			return
		}
	} else if req.Complexity >= 1 && req.Complexity <= 5 {
		tier = "C" + strconv.Itoa(req.Complexity)
	}
	if tier == "" {
		in := service.ComputeIntake(uuidToString(issueID), req.ScopeLayer, req.ScopeACCount, req.ScopeEstFiles, req.ScopeRepos)
		tier = in.ComplexityTier
	}
	// No tier means no scope information. Do not invent C1 or C3 here: the
	// intake row needs a real tier, so an empty body is rejected.
	if tier == "" {
		writeError(w, http.StatusBadRequest, "complexity_tier, complexity, or scope fields are required")
		return
	}
	in := service.IntakeForTier(tier, uuidToString(issueID), req.ScopeLayer, req.ScopeACCount, req.ScopeEstFiles, req.ScopeRepos)
	// A manual PUT saves unlocked. Only the in_progress hook stamps locked_at.
	var unlocked pgtype.Timestamptz
	row, err := h.Queries.UpsertMmxTaskIntake(r.Context(), db.UpsertMmxTaskIntakeParams{
		IssueID:             issueID,
		ComplexityTier:      pgtype.Text{String: in.ComplexityTier, Valid: true},
		ComplexityScore:     pgtype.Float8{Float64: in.ComplexityScore, Valid: true},
		ScopeRepos:          in.ScopeRepos,
		ScopeLayer:          in.ScopeLayer,
		ScopeAcCount:        pgtype.Int4{Int32: int32(in.ScopeACCount), Valid: true},
		ScopeEstFiles:       pgtype.Int4{Int32: int32(in.ScopeEstFiles), Valid: true},
		ExpectedWorktimeMin: pgtype.Float8{Float64: in.ExpectedWorktimeMin, Valid: true},
		ExpectedEffTokens:   int8Param(in.ExpectedEffTokens),
		ExpectedTurns:       pgtype.Int4{Int32: int32(in.ExpectedTurns), Valid: true},
		ExpectedHandoffs:    pgtype.Int4{Int32: int32(in.ExpectedHandoffs), Valid: true},
		LockedAt:            unlocked,
		Source:              "manual",
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// M-1278: the upsert carries ON CONFLICT DO UPDATE ... WHERE
		// locked_at IS NULL, so the lock check and the write are one
		// statement — a locked intake updates zero rows and there is no
		// check-then-write race between concurrent writers.
		writeError(w, http.StatusConflict, "intake is locked")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "upsert failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": uuidToString(row.ID), "complexity_tier": nullableText(row.ComplexityTier)})
}

// mmxRollupRoleCap bounds the summary's by_role list so the summary stays under
// the 4KB budget however many roles exist. The cells view is not capped.
const mmxRollupRoleCap = 10

// mmxRollupPruneCap bounds the summary's prune_set for the same 4KB budget.
const mmxRollupPruneCap = 10

// mmxRollupQualityOrder is the fixed order of model-quality buckets in the summary.
var mmxRollupQualityOrder = []string{"low", "mid", "high", "unrated"}

type mmxViolationStat struct {
	Count   int64 `json:"count"`
	Checked int64 `json:"checked"`
}

type mmxSkillStat struct {
	InjectedRuns int64
	LoadedRuns   int64
}

type mmxMCPServerStat struct {
	AttachedRuns int64
	UsedRuns     int64
}

// mmxContextReceipt is the subset of the stored context receipt the rollup
// reads: injected skills and attached MCP servers.
type mmxContextReceipt struct {
	MCPServers []string `json:"mcp_servers"`
	Sources    []struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"sources"`
}

func parseMmxContextReceipt(raw []byte) (mmxContextReceipt, bool) {
	var r mmxContextReceipt
	if len(raw) == 0 {
		return r, false
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, false
	}
	return r, true
}

// rollupAgg accumulates one stratum. Sums and counts stay raw so strata add
// without precision loss; averages are derived only at output time.
type rollupAgg struct {
	TotalRuns, InfraFailures, AgentRuns int64
	RawN, RawSum, AdjN, AdjSum          int64
	AdjustedN, AdjustedSum              int64
}

func (a *rollupAgg) merge(c rollupAgg) {
	a.TotalRuns += c.TotalRuns
	a.InfraFailures += c.InfraFailures
	a.AgentRuns += c.AgentRuns
	a.RawN += c.RawN
	a.RawSum += c.RawSum
	a.AdjN += c.AdjN
	a.AdjSum += c.AdjSum
	a.AdjustedN += c.AdjustedN
	a.AdjustedSum += c.AdjustedSum
}

func addRollupStratum(m map[string]*rollupAgg, key string, c rollupAgg) {
	if m[key] == nil {
		m[key] = &rollupAgg{}
	}
	m[key].merge(c)
}

// rollupAvg is nil (JSON null) when no run in the stratum was scored, so an
// unscored stratum never reads as a 0.0 average.
func rollupAvg(sum, n int64) *float64 {
	if n == 0 {
		return nil
	}
	v := float64(sum) / float64(n)
	return &v
}

func (a rollupAgg) fields() map[string]any {
	return map[string]any{
		"total_runs":         a.TotalRuns,
		"infra_failures":     a.InfraFailures,
		"agent_runs":         a.AgentRuns,
		"avg_raw_score":      rollupAvg(a.RawSum, a.RawN),
		"avg_model_adj":      rollupAvg(a.AdjSum, a.AdjN),
		"avg_adjusted_score": rollupAvg(a.AdjustedSum, a.AdjustedN),
	}
}

func (h *Handler) rsiRollup(w http.ResponseWriter, r *http.Request) {
	wsID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, uuidToString(wsID))
	if !ok {
		return
	}
	view := r.URL.Query().Get("view")
	if view == "" {
		view = "summary"
	}
	if view != "summary" && view != "cells" {
		writeError(w, http.StatusBadRequest, "view must be summary or cells")
		return
	}
	since, until, err := parseMmxMetricsWindow(r, 24*time.Hour)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	isSummary := view == "summary"

	type runRow struct {
		ID                pgtype.UUID
		TaskID            pgtype.UUID
		IssueID           pgtype.UUID
		AgentRole         string
		ModelID           string
		ModelQuality      string
		ComplexityTier    string
		InfraFailure      bool
		FastPath          bool
		OutcomeClass      string
		RawScore          pgtype.Int4
		ModelAdjScore     pgtype.Int4
		HarnessLift       pgtype.Int4
		RetroAdjustment   pgtype.Int4
		WorktimeRatio     pgtype.Float8
		CostPerComplexity pgtype.Float8
		TurnsRatio        pgtype.Float8
		IdentityScore     pgtype.Int4
		CiFirstPass       pgtype.Bool
		McpServersUsed    []string
		SkillsLoadedNames []string
		ContextManifest   []byte
		HasReceipt        bool
		SkillsObservable  bool
		McpObservable     bool
		InitContextTokens pgtype.Int8
		EffectiveTokens   pgtype.Int8
		DigestBypassOk    pgtype.Bool
		ScoringVersion    pgtype.Int4
	}
	var runs []runRow
	scoringVersions := map[int]struct{}{}
	var q string
	if isSummary {
		q = `SELECT r.task_id, r.issue_id, r.agent_role, r.model_quality,
			r.complexity_tier, r.infra_failure, r.outcome_class, r.raw_score, r.model_adj_score,
			r.harness_lift, r.retro_adjustment, r.digest_bypass_ok
			FROM mmx_run_score r
			LEFT JOIN issue i ON i.id = r.issue_id
			WHERE r.workspace_id = $1
			  AND r.created_at >= $2
			  AND ($3::timestamptz IS NULL OR r.created_at < $3)
			  AND ($4::uuid[] IS NULL OR i.project_id IS NULL OR NOT (i.project_id = ANY($4::uuid[])))`
	} else {
		q = `SELECT r.id, r.task_id, r.issue_id, r.agent_role, r.model_id, r.model_quality,
			r.complexity_tier, r.infra_failure, r.fast_path, r.outcome_class, r.raw_score, r.model_adj_score,
			r.harness_lift, r.retro_adjustment, r.worktime_ratio, r.cost_per_complexity,
			r.turns_ratio, r.identity_score, r.ci_first_pass, r.mcp_servers_used,
			r.skills_loaded_names, r.context_manifest_json,
			(r.context_manifest_json IS NOT NULL AND r.context_manifest_json <> '{}'::jsonb),
			(r.skills_loaded_names IS NOT NULL),
			(r.mcp_servers_used IS NOT NULL),
			r.init_context_tokens, r.effective_tokens, r.digest_bypass_ok, r.scoring_version
			FROM mmx_run_score r
			LEFT JOIN issue i ON i.id = r.issue_id
			WHERE r.workspace_id = $1
			  AND r.created_at >= $2
			  AND ($3::timestamptz IS NULL OR r.created_at < $3)
			  AND ($4::uuid[] IS NULL OR i.project_id IS NULL OR NOT (i.project_id = ANY($4::uuid[])))`
	}
	rrows, err := h.DB.Query(r.Context(), q, wsID, pgtype.Timestamptz{Time: since, Valid: true}, until, hidden.Param())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rollup failed")
		slog.Error("rollup query failed", "err", err)
		return
	}
	defer rrows.Close()
	for rrows.Next() {
		var rr runRow
		if isSummary {
			var taskID, issueID pgtype.UUID
			var agentRole, modelQuality, complexityTier, outcomeClass pgtype.Text
			var infra bool
			var rawScore, modelAdjScore, harnessLift pgtype.Int4
			var digest pgtype.Bool
			if err := rrows.Scan(
				&taskID, &issueID, &agentRole, &modelQuality,
				&complexityTier, &infra, &outcomeClass, &rawScore,
				&modelAdjScore, &harnessLift, &rr.RetroAdjustment, &digest,
			); err != nil {
				writeError(w, http.StatusInternalServerError, "rollup failed")
				slog.Error("rollup scan failed", "err", err)
				return
			}
			rr.TaskID = taskID
			rr.IssueID = issueID
			if agentRole.Valid {
				rr.AgentRole = agentRole.String
			}
			rr.ModelQuality = modelQuality.String
			rr.ComplexityTier = complexityTier.String
			rr.InfraFailure = infra
			rr.OutcomeClass = outcomeClass.String
			rr.RawScore = rawScore
			rr.ModelAdjScore = modelAdjScore
			rr.HarnessLift = harnessLift
			rr.DigestBypassOk = digest
			runs = append(runs, rr)
			continue
		}
		var issueID pgtype.UUID
		var agentRole, modelID, modelQuality, complexityTier, outcomeClass pgtype.Text
		var rawScore, modelAdjScore, harnessLift pgtype.Int4
		var identityScore pgtype.Int4
		var ciFirstPass pgtype.Bool
		var mcp []string
		var skills []string
		var manifest []byte
		var hasReceipt, skillsObservable, mcpObservable bool
		var initCtx, effTokens pgtype.Int8
		var worktime, cost, turns pgtype.Float8
		var infra, fast bool
		var digest pgtype.Bool
		var scoringVersion pgtype.Int4
		var id, taskID pgtype.UUID
		if err := rrows.Scan(
			&id, &taskID, &issueID, &agentRole, &modelID, &modelQuality,
			&complexityTier, &infra, &fast, &outcomeClass, &rawScore,
			&modelAdjScore, &harnessLift, &rr.RetroAdjustment, &worktime, &cost, &turns,
			&identityScore, &ciFirstPass, &mcp, &skills, &manifest,
			&hasReceipt, &skillsObservable, &mcpObservable,
			&initCtx, &effTokens, &digest, &scoringVersion,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "rollup failed")
			slog.Error("rollup scan failed", "err", err)
			return
		}
		rr.ID = id
		rr.TaskID = taskID
		rr.IssueID = issueID
		rr.AgentRole = agentRole.String
		if !agentRole.Valid {
			rr.AgentRole = ""
		}
		rr.ModelID = modelID.String
		rr.ModelQuality = modelQuality.String
		rr.ComplexityTier = complexityTier.String
		rr.InfraFailure = infra
		rr.FastPath = fast
		rr.OutcomeClass = outcomeClass.String
		rr.RawScore = rawScore
		rr.ModelAdjScore = modelAdjScore
		rr.HarnessLift = harnessLift
		rr.WorktimeRatio = worktime
		rr.CostPerComplexity = cost
		rr.TurnsRatio = turns
		rr.IdentityScore = identityScore
		rr.CiFirstPass = ciFirstPass
		rr.McpServersUsed = mcp
		rr.SkillsLoadedNames = skills
		rr.ContextManifest = manifest
		rr.HasReceipt = hasReceipt
		rr.SkillsObservable = skillsObservable
		rr.McpObservable = mcpObservable
		rr.InitContextTokens = initCtx
		rr.EffectiveTokens = effTokens
		rr.DigestBypassOk = digest
		rr.ScoringVersion = scoringVersion
		if scoringVersion.Valid {
			scoringVersions[int(scoringVersion.Int32)] = struct{}{}
		}
		runs = append(runs, rr)
	}
	if err := rrows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "rollup failed")
		return
	}

	qualityBucket := func(q string) string {
		if q == "" {
			return "unrated"
		}
		n, err := strconv.Atoi(q)
		if err != nil {
			return "unrated"
		}
		if n <= 56 {
			return "low"
		}
		if n <= 68 {
			return "mid"
		}
		return "high"
	}
	// NULL is unknown, never bucket "0": a run with no measured context size
	// must not be grouped with one that measured zero.
	initBucket := func(v pgtype.Int8) string {
		if !v.Valid {
			return "unknown"
		}
		n := v.Int64
		switch {
		case n <= 0:
			return "0"
		case n <= 4096:
			return "1-4k"
		case n <= 16384:
			return "4k-16k"
		default:
			return "16k+"
		}
	}
	l5Bucket := func(v pgtype.Int8) string {
		if !v.Valid {
			return "unknown"
		}
		n := v.Int64
		switch {
		case n <= 0:
			return "0"
		case n <= 100000:
			return "1-100k"
		case n <= 500000:
			return "100-500k"
		default:
			return "500k+"
		}
	}

	// Sum is float64: worktime_ratio / cost_per_complexity / turns_ratio are
	// fractional and must never be rounded into an integer bucket.
	type metric struct {
		Sum float64 `json:"sum"`
		N   int64   `json:"n"`
	}
	addMetric := func(m *metric, v any) {
		switch val := v.(type) {
		case int:
			m.Sum += float64(val)
			m.N++
		case int32:
			m.Sum += float64(val)
			m.N++
		case int64:
			m.Sum += float64(val)
			m.N++
		case float64:
			m.Sum += val
			m.N++
		case bool:
			if val {
				m.Sum++
			}
			m.N++
		}
	}
	// cell aggregation
	type cellAgg struct {
		TotalRuns, InfraFailures, AgentRuns, AgentFailures, FastPathRuns                                                          int64
		RawScore, ModelAdjScore, Lift, AdjustedScore, WorktimeRatio, CostPerComplexity, TurnsRatio, IdentityScore, FirstPassClean metric
	}
	type ckey struct{ Tier, Role, Bucket string }
	cells := map[ckey]*cellAgg{}
	getCell := func(k ckey) *cellAgg {
		if cells[k] == nil {
			cells[k] = &cellAgg{}
		}
		return cells[k]
	}
	// skills/mcp per role; injected/attached come from the context receipt,
	// loaded/used from the observable run columns.
	skillsByRole := map[string]map[string]*mmxSkillStat{}
	mcpByRole := map[string]map[string]*mmxMCPServerStat{}
	contextCells := map[string]*struct {
		ModelID, Role, InitBucket, L5Bucket string
		Lift                                metric
	}{}
	var bottomRuns []map[string]any
	digest := metric{}
	var totalRuns, infraFailures, agentFailures, fastPathRuns int64
	agentRunsTotal := int64(0)
	// for summary by role/tier/quality
	type agg struct {
		TotalRuns, InfraFailures, AgentRuns                int64
		RawN, RawSum, ModelAdjN, ModelAdjSum, AdjN, AdjSum int64
		AdjustedN, AdjustedSum                             int64
	}
	mergeAgg := func(a *agg, c agg) {
		a.TotalRuns += c.TotalRuns
		a.InfraFailures += c.InfraFailures
		a.AgentRuns += c.AgentRuns
		a.RawN += c.RawN
		a.RawSum += c.RawSum
		a.ModelAdjN += c.ModelAdjN
		a.ModelAdjSum += c.ModelAdjSum
		a.AdjN += c.AdjN
		a.AdjSum += c.AdjSum
		a.AdjustedN += c.AdjustedN
		a.AdjustedSum += c.AdjustedSum
	}
	total := agg{}
	byTier := map[string]*agg{}
	byRole := map[string]*agg{}
	byQuality := map[string]*agg{}
	addStratum := func(m map[string]*agg, key string, c agg) {
		if m[key] == nil {
			m[key] = &agg{}
		}
		mergeAgg(m[key], c)
	}

	for _, rr := range runs {
		tier := rr.ComplexityTier
		if tier == "" {
			tier = "unknown"
		}
		role := rr.AgentRole
		if role == "" {
			role = "unknown"
		}
		bucket := qualityBucket(rr.ModelQuality)
		totalRuns++
		if rr.InfraFailure {
			infraFailures++
		} else {
			agentRunsTotal++
		}
		if rr.OutcomeClass == "agent_failure" && !rr.InfraFailure {
			agentFailures++
		}
		if rr.DigestBypassOk.Valid {
			addMetric(&digest, rr.DigestBypassOk.Bool)
		}

		if !isSummary {
			k := ckey{tier, role, bucket}
			ca := getCell(k)
			ca.TotalRuns++
			if rr.InfraFailure {
				ca.InfraFailures++
			} else {
				ca.AgentRuns++
			}
			if rr.OutcomeClass == "agent_failure" && !rr.InfraFailure {
				ca.AgentFailures++
			}
			if rr.FastPath {
				ca.FastPathRuns++
				fastPathRuns++
			}
			if rr.RawScore.Valid && !rr.InfraFailure {
				addMetric(&ca.RawScore, int(rr.RawScore.Int32))
			}
			if rr.ModelAdjScore.Valid && !rr.InfraFailure {
				addMetric(&ca.ModelAdjScore, int(rr.ModelAdjScore.Int32))
			}
			if rr.HarnessLift.Valid && !rr.InfraFailure {
				addMetric(&ca.Lift, int(rr.HarnessLift.Int32))
			}
			if rr.RawScore.Valid && !rr.InfraFailure {
				adj := rr.RawScore.Int32
				if rr.RetroAdjustment.Valid {
					adj += rr.RetroAdjustment.Int32
				}
				addMetric(&ca.AdjustedScore, int(adj))
			}
			if rr.WorktimeRatio.Valid && !rr.InfraFailure {
				addMetric(&ca.WorktimeRatio, rr.WorktimeRatio.Float64)
			}
			if rr.CostPerComplexity.Valid && !rr.InfraFailure {
				addMetric(&ca.CostPerComplexity, rr.CostPerComplexity.Float64)
			}
			if rr.TurnsRatio.Valid && !rr.InfraFailure {
				addMetric(&ca.TurnsRatio, rr.TurnsRatio.Float64)
			}
			if rr.IdentityScore.Valid && !rr.InfraFailure {
				addMetric(&ca.IdentityScore, int(rr.IdentityScore.Int32))
			}
			if rr.CiFirstPass.Valid && !rr.InfraFailure {
				addMetric(&ca.FirstPassClean, rr.CiFirstPass.Bool)
			}

			// Skills/MCP attribution needs a receipt (for injected/attached),
			// an observable run column (for loaded/used), and the current
			// scoring version (M-1337) so legacy v1 rows with receipt-unioned
			// mcp_servers_used or unobservable 0 skill loads never feed prune_set.
			if rr.HasReceipt && rr.ScoringVersion.Valid && int(rr.ScoringVersion.Int32) >= service.MmxScoringVersion {
				if receipt, ok := parseMmxContextReceipt(rr.ContextManifest); ok {
					if rr.SkillsObservable {
						if skillsByRole[role] == nil {
							skillsByRole[role] = map[string]*mmxSkillStat{}
						}
						injected := map[string]struct{}{}
						for _, src := range receipt.Sources {
							if src.Kind == "skill" && src.Name != "" {
								injected[src.Name] = struct{}{}
							}
						}
						for name := range injected {
							if skillsByRole[role][name] == nil {
								skillsByRole[role][name] = &mmxSkillStat{}
							}
							skillsByRole[role][name].InjectedRuns++
						}
						loaded := map[string]struct{}{}
						for _, name := range rr.SkillsLoadedNames {
							if name != "" {
								loaded[name] = struct{}{}
							}
						}
						for name := range loaded {
							if skillsByRole[role][name] == nil {
								skillsByRole[role][name] = &mmxSkillStat{}
							}
							skillsByRole[role][name].LoadedRuns++
						}
					}
					if rr.McpObservable {
						if mcpByRole[role] == nil {
							mcpByRole[role] = map[string]*mmxMCPServerStat{}
						}
						attached := map[string]struct{}{}
						for _, name := range receipt.MCPServers {
							if name != "" {
								attached[name] = struct{}{}
							}
						}
						for name := range attached {
							if mcpByRole[role][name] == nil {
								mcpByRole[role][name] = &mmxMCPServerStat{}
							}
							mcpByRole[role][name].AttachedRuns++
						}
						used := map[string]struct{}{}
						for _, name := range rr.McpServersUsed {
							if name != "" {
								used[name] = struct{}{}
							}
						}
						for name := range used {
							if mcpByRole[role][name] == nil {
								mcpByRole[role][name] = &mmxMCPServerStat{}
							}
							mcpByRole[role][name].UsedRuns++
						}
					}
				}
			}
			// context cells
			initB := initBucket(rr.InitContextTokens)
			l5B := l5Bucket(rr.EffectiveTokens)
			ck := rr.ModelID + "|" + role + "|" + initB + "|" + l5B
			if contextCells[ck] == nil {
				contextCells[ck] = &struct {
					ModelID, Role, InitBucket, L5Bucket string
					Lift                                metric
				}{ModelID: rr.ModelID, Role: role, InitBucket: initB, L5Bucket: l5B}
			}
			if rr.HarnessLift.Valid && !rr.InfraFailure {
				addMetric(&contextCells[ck].Lift, int(rr.HarnessLift.Int32))
			}
		}

		// summary strata
		cell := agg{
			TotalRuns: 1, InfraFailures: 0, AgentRuns: 0,
		}
		if rr.InfraFailure {
			cell.InfraFailures = 1
		} else {
			cell.AgentRuns = 1
		}
		if rr.RawScore.Valid && !rr.InfraFailure {
			cell.RawN++
			cell.RawSum += int64(rr.RawScore.Int32)
		}
		if rr.ModelAdjScore.Valid && !rr.InfraFailure {
			cell.ModelAdjN++
			cell.ModelAdjSum += int64(rr.ModelAdjScore.Int32)
		}
		// model_adj_score column not selected; use raw+? skip
		if rr.RawScore.Valid && !rr.InfraFailure {
			cell.AdjN++
			cell.AdjSum += int64(rr.RawScore.Int32) + func() int64 {
				if rr.RetroAdjustment.Valid {
					return int64(rr.RetroAdjustment.Int32)
				}
				return 0
			}()
			cell.AdjustedN++
			cell.AdjustedSum += int64(rr.RawScore.Int32) + func() int64 {
				if rr.RetroAdjustment.Valid {
					return int64(rr.RetroAdjustment.Int32)
				}
				return 0
			}()
		}
		mergeAgg(&total, cell)
		addStratum(byTier, tier, cell)
		addStratum(byRole, role, cell)
		addStratum(byQuality, bucket, cell)

		// bottom runs
		if !rr.InfraFailure && rr.HarnessLift.Valid {
			bottomRuns = append(bottomRuns, map[string]any{
				"task_id": uuidToString(rr.TaskID), "issue_id": uuidToStringPtr(rr.IssueID), "harness_lift": rr.HarnessLift.Int32,
			})
		}
	}
	sort.Slice(bottomRuns, func(i, j int) bool {
		return bottomRuns[i]["harness_lift"].(int32) < bottomRuns[j]["harness_lift"].(int32)
	})
	if len(bottomRuns) > 3 {
		bottomRuns = bottomRuns[:3]
	}

	// prune_set: top unused skills/MCPs per role (injected/attached but never
	// loaded/used). Runs with no receipt or unobservable loads are already
	// excluded from skillsByRole/mcpByRole.
	pruneSet := []map[string]any{}
	for role, m := range skillsByRole {
		for name, v := range m {
			if v.InjectedRuns > 0 && v.LoadedRuns == 0 {
				pruneSet = append(pruneSet, map[string]any{
					"kind":          "skill",
					"name":          name,
					"agent_role":    role,
					"injected_runs": v.InjectedRuns,
					"loaded_runs":   v.LoadedRuns,
				})
			}
		}
	}
	for role, m := range mcpByRole {
		for name, v := range m {
			if v.AttachedRuns > 0 && v.UsedRuns == 0 {
				pruneSet = append(pruneSet, map[string]any{
					"kind":          "mcp",
					"name":          name,
					"agent_role":    role,
					"attached_runs": v.AttachedRuns,
					"used_runs":     v.UsedRuns,
				})
			}
		}
	}
	// Most often injected/attached first; name then role keep ties stable.
	pruneKey := func(e map[string]any) (int64, string) {
		n, _ := e["injected_runs"].(int64)
		if n == 0 {
			n, _ = e["attached_runs"].(int64)
		}
		return n, fmt.Sprintf("%s\x00%s\x00%s", e["name"], e["agent_role"], e["kind"])
	}
	sort.Slice(pruneSet, func(i, j int) bool {
		ni, ki := pruneKey(pruneSet[i])
		nj, kj := pruneKey(pruneSet[j])
		if ni != nj {
			return ni > nj
		}
		return ki < kj
	})
	if len(pruneSet) > mmxRollupPruneCap {
		pruneSet = pruneSet[:mmxRollupPruneCap]
	}

	// active WIP by role: currently queued/dispatched/running tasks, scoped to
	// non-hidden projects. Best-effort; an empty map when the query fails.
	activeWipByRole := map[string]any{}
	awRows, awErr := h.DB.Query(r.Context(), `
		SELECT COALESCE(NULLIF(a.role, ''), NULLIF(a.tier_role, ''), 'unknown')::text, COUNT(*)::bigint
		FROM agent_task_queue q
		JOIN agent a ON a.id = q.agent_id
		LEFT JOIN issue i ON i.id = q.issue_id
		WHERE a.workspace_id = $1
		  AND q.status IN ('queued', 'dispatched', 'running')
		  AND ($2::uuid[] IS NULL OR i.project_id IS NULL OR NOT (i.project_id = ANY($2::uuid[])))
		GROUP BY 1`, wsID, hidden.Param())
	if awErr != nil {
		slog.Error("active wip query failed", "err", awErr)
	} else {
		defer awRows.Close()
		for awRows.Next() {
			var role string
			var n int64
			if err := awRows.Scan(&role, &n); err != nil {
				slog.Error("active wip scan failed", "err", err)
				continue
			}
			activeWipByRole[role] = n
		}
		if err := awRows.Err(); err != nil {
			slog.Error("active wip rows failed", "err", err)
		}
	}
	// Identity violations are derived deterministically from activity_log
	// agent events plus agent.role and the locked intake tier. checked is the
	// number of candidate agent events evaluated for that tag.
	violations := map[string]mmxViolationStat{
		"role_drift":          {},
		"unnecessary_handoff": {},
	}
	windowParams := []any{wsID, pgtype.Timestamptz{Time: since, Valid: true}, until, hidden.Param()}
	var roleDriftCount, roleDriftChecked int64
	if err := h.DB.QueryRow(r.Context(), `
		SELECT
			COUNT(*) FILTER (WHERE COALESCE(NULLIF(a.role, ''), a.tier_role) = 'engineer')::bigint,
			COUNT(*)::bigint
		FROM activity_log al
		JOIN agent a ON a.id = al.actor_id AND a.workspace_id = al.workspace_id
		LEFT JOIN issue i ON i.id = al.issue_id
		WHERE al.workspace_id = $1
		  AND al.action = 'status_changed'
		  AND al.actor_type = 'agent'
		  AND al.details->>'to' = 'done'
		  AND al.created_at >= $2
		  AND ($3::timestamptz IS NULL OR al.created_at < $3)
		  AND ($4::uuid[] IS NULL OR i.project_id IS NULL OR NOT (i.project_id = ANY($4::uuid[])))`,
		windowParams...).Scan(&roleDriftCount, &roleDriftChecked); err != nil {
		slog.Error("role_drift violation query failed", "err", err)
	} else {
		violations["role_drift"] = mmxViolationStat{Count: roleDriftCount, Checked: roleDriftChecked}
	}
	var handoffCount, handoffChecked int64
	if err := h.DB.QueryRow(r.Context(), `
		SELECT
			COUNT(*) FILTER (WHERE
				COALESCE(NULLIF(actor.role, ''), actor.tier_role) = 'architect'
				AND target.id IS NOT NULL
				AND COALESCE(NULLIF(target.role, ''), target.tier_role) = 'engineer'
				AND it.complexity_tier = 'C1')::bigint,
			COUNT(*)::bigint
		FROM activity_log al
		JOIN agent actor ON actor.id = al.actor_id AND actor.workspace_id = al.workspace_id
		LEFT JOIN agent target ON al.details->>'to_type' = 'agent'
			AND target.id = CASE WHEN al.details->>'to_id' ~ '^[0-9a-fA-F-]{36}$'
				THEN (al.details->>'to_id')::uuid END
		LEFT JOIN mmx_task_intake it ON it.issue_id = al.issue_id
		LEFT JOIN issue i ON i.id = al.issue_id
		WHERE al.workspace_id = $1
		  AND al.action = 'assignee_changed'
		  AND al.actor_type = 'agent'
		  AND al.created_at >= $2
		  AND ($3::timestamptz IS NULL OR al.created_at < $3)
		  AND ($4::uuid[] IS NULL OR i.project_id IS NULL OR NOT (i.project_id = ANY($4::uuid[])))`,
		windowParams...).Scan(&handoffCount, &handoffChecked); err != nil {
		slog.Error("unnecessary_handoff violation query failed", "err", err)
	} else {
		violations["unnecessary_handoff"] = mmxViolationStat{Count: handoffCount, Checked: handoffChecked}
	}
	violationsUnsourced := []map[string]any{
		{
			"tag":    "role_drift",
			"check":  "orchestrator_push_or_pr",
			"reason": "GitHub push/pull_request events record the human or App actor, not the Orchestrator run id, so Orchestrator pushes/PR opens have no server source",
		},
		{
			"tag":    "unverified_claim",
			"check":  "unverified_claim",
			"reason": "no server source records an agent claim that work was verified; per the rollup contract it is not reported as a violation count",
		},
	}

	untilOut := any(nil)
	if until.Valid {
		untilOut = until.Time.Format(time.RFC3339)
	}

	if view == "cells" {
		// build cells array
		cellList := make([]map[string]any, 0, len(cells))
		for k, ca := range cells {
			cellList = append(cellList, map[string]any{
				"complexity_tier": k.Tier, "agent_role": k.Role, "quality_bucket": k.Bucket,
				"total_runs":     ca.TotalRuns,
				"infra_failures": ca.InfraFailures,
				"agent_runs":     ca.AgentRuns, "agent_failures": ca.AgentFailures,
				"fast_path_runs": ca.FastPathRuns,
				"raw_score":      ca.RawScore, "model_adj_score": ca.ModelAdjScore, "lift": ca.Lift,
				"adjusted_score": ca.AdjustedScore, "worktime_ratio": ca.WorktimeRatio,
				"cost_per_complexity": ca.CostPerComplexity, "turns_ratio": ca.TurnsRatio,
				"identity_score": ca.IdentityScore, "first_pass_clean": ca.FirstPassClean,
			})
		}
		// skills by role
		skillsOut := map[string]any{}
		skillsList := []map[string]any{}
		for role, m := range skillsByRole {
			arr := []map[string]any{}
			for name, v := range m {
				arr = append(arr, map[string]any{"name": name, "injected_runs": v.InjectedRuns, "loaded_runs": v.LoadedRuns})
			}
			sort.Slice(arr, func(i, j int) bool { return arr[i]["name"].(string) < arr[j]["name"].(string) })
			skillsOut[role] = arr
			skillsList = append(skillsList, map[string]any{"role": role, "skills": arr})
		}
		sort.Slice(skillsList, func(i, j int) bool { return skillsList[i]["role"].(string) < skillsList[j]["role"].(string) })
		mcpOut := map[string]any{}
		mcpList := []map[string]any{}
		for role, m := range mcpByRole {
			arr := []map[string]any{}
			for name, v := range m {
				arr = append(arr, map[string]any{"name": name, "attached_runs": v.AttachedRuns, "used_runs": v.UsedRuns})
			}
			sort.Slice(arr, func(i, j int) bool { return arr[i]["name"].(string) < arr[j]["name"].(string) })
			mcpOut[role] = arr
			mcpList = append(mcpList, map[string]any{"role": role, "mcp_servers": arr})
		}
		sort.Slice(mcpList, func(i, j int) bool { return mcpList[i]["role"].(string) < mcpList[j]["role"].(string) })
		// context cells
		ctxList := []map[string]any{}
		for _, c := range contextCells {
			ctxList = append(ctxList, map[string]any{
				"model_id": c.ModelID, "agent_role": c.Role,
				"init_context_bucket": c.InitBucket, "l5_tokens_bucket": c.L5Bucket,
				"lift": c.Lift,
			})
		}
		sort.Slice(ctxList, func(i, j int) bool {
			if ctxList[i]["model_id"].(string) != ctxList[j]["model_id"].(string) {
				return ctxList[i]["model_id"].(string) < ctxList[j]["model_id"].(string)
			}
			if ctxList[i]["agent_role"].(string) != ctxList[j]["agent_role"].(string) {
				return ctxList[i]["agent_role"].(string) < ctxList[j]["agent_role"].(string)
			}
			if ctxList[i]["init_context_bucket"].(string) != ctxList[j]["init_context_bucket"].(string) {
				return ctxList[i]["init_context_bucket"].(string) < ctxList[j]["init_context_bucket"].(string)
			}
			return ctxList[i]["l5_tokens_bucket"].(string) < ctxList[j]["l5_tokens_bucket"].(string)
		})
		sort.Slice(cellList, func(i, j int) bool {
			if cellList[i]["complexity_tier"].(string) != cellList[j]["complexity_tier"].(string) {
				return cellList[i]["complexity_tier"].(string) < cellList[j]["complexity_tier"].(string)
			}
			if cellList[i]["agent_role"].(string) != cellList[j]["agent_role"].(string) {
				return cellList[i]["agent_role"].(string) < cellList[j]["agent_role"].(string)
			}
			return cellList[i]["quality_bucket"].(string) < cellList[j]["quality_bucket"].(string)
		})
		// digest bypass rate (null when no samples)
		var digestRate *float64
		if digest.N > 0 {
			v := digest.Sum / float64(digest.N)
			digestRate = &v
		}
		versionList := make([]int, 0, len(scoringVersions))
		for v := range scoringVersions {
			versionList = append(versionList, v)
		}
		sort.Ints(versionList)
		writeJSON(w, http.StatusOK, map[string]any{
			"cells":  cellList,
			"skills": skillsList, "skills_by_role": skillsOut,
			"mcp_servers": mcpList, "mcp_servers_by_role": mcpOut,
			"context_cells":        ctxList,
			"digest_bypass":        digest,
			"digest_bypass_rate":   digestRate,
			"scoring_versions":     versionList,
			"active_wip_by_role":   activeWipByRole,
			"violations":           violations,
			"violations_unsourced": violationsUnsourced,
			"since":                since.Format(time.RFC3339), "until": untilOut,
		})
		return
	}

	// summary
	tiers := make([]string, 0, len(byTier))
	for k := range byTier {
		tiers = append(tiers, k)
	}
	sort.Strings(tiers)
	byComplexity := make([]map[string]any, 0, len(tiers))
	for _, k := range tiers {
		m := map[string]any{
			"complexity_tier":    k,
			"total_runs":         byTier[k].TotalRuns,
			"infra_failures":     byTier[k].InfraFailures,
			"agent_runs":         byTier[k].AgentRuns,
			"avg_raw_score":      rollupAvg(byTier[k].RawSum, byTier[k].RawN),
			"avg_model_adj":      rollupAvg(byTier[k].ModelAdjSum, byTier[k].ModelAdjN),
			"avg_adjusted_score": rollupAvg(byTier[k].AdjustedSum, byTier[k].AdjustedN),
		}
		byComplexity = append(byComplexity, m)
	}
	byQualityOut := make([]map[string]any, 0, len(mmxRollupQualityOrder))
	for _, k := range mmxRollupQualityOrder {
		ag := agg{}
		if byQuality[k] != nil {
			ag = *byQuality[k]
		}
		m := map[string]any{
			"quality_bucket":     k,
			"total_runs":         ag.TotalRuns,
			"infra_failures":     ag.InfraFailures,
			"agent_runs":         ag.AgentRuns,
			"avg_raw_score":      rollupAvg(ag.RawSum, ag.RawN),
			"avg_model_adj":      rollupAvg(ag.ModelAdjSum, ag.ModelAdjN),
			"avg_adjusted_score": rollupAvg(ag.AdjustedSum, ag.AdjustedN),
		}
		byQualityOut = append(byQualityOut, m)
	}
	type roleStratum struct {
		name string
		agg  *agg
	}
	roles := make([]roleStratum, 0, len(byRole))
	for k, v := range byRole {
		roles = append(roles, roleStratum{name: k, agg: v})
	}
	sort.Slice(roles, func(i, j int) bool {
		if roles[i].agg.AgentRuns != roles[j].agg.AgentRuns {
			return roles[i].agg.AgentRuns > roles[j].agg.AgentRuns
		}
		return roles[i].name < roles[j].name
	})
	roleOmitted := 0
	if len(roles) > mmxRollupRoleCap {
		roleOmitted = len(roles) - mmxRollupRoleCap
		roles = roles[:mmxRollupRoleCap]
	}
	byRoleOut := make([]map[string]any, 0, len(roles))
	for _, rs := range roles {
		m := map[string]any{
			"agent_role":         rs.name,
			"total_runs":         rs.agg.TotalRuns,
			"infra_failures":     rs.agg.InfraFailures,
			"agent_runs":         rs.agg.AgentRuns,
			"avg_raw_score":      rollupAvg(rs.agg.RawSum, rs.agg.RawN),
			"avg_model_adj":      rollupAvg(rs.agg.ModelAdjSum, rs.agg.ModelAdjN),
			"avg_adjusted_score": rollupAvg(rs.agg.AdjustedSum, rs.agg.AdjustedN),
		}
		byRoleOut = append(byRoleOut, m)
	}
	var infraRate *float64
	var agentRate *float64
	if totalRuns > 0 {
		v := float64(infraFailures) / float64(totalRuns)
		infraRate = &v
	}
	if agentRunsTotal > 0 {
		v := float64(agentFailures) / float64(agentRunsTotal)
		agentRate = &v
	}
	var digestRate *float64
	if digest.N > 0 {
		v := digest.Sum / float64(digest.N)
		digestRate = &v
	}
	out := map[string]any{
		"total_runs":           total.TotalRuns,
		"infra_failures":       total.InfraFailures,
		"agent_runs":           total.AgentRuns,
		"avg_raw_score":        rollupAvg(total.RawSum, total.RawN),
		"avg_model_adj":        rollupAvg(total.ModelAdjSum, total.ModelAdjN),
		"avg_adjusted_score":   rollupAvg(total.AdjustedSum, total.AdjustedN),
		"by_complexity":        byComplexity,
		"by_quality":           byQualityOut,
		"by_role":              byRoleOut,
		"roles_omitted":        roleOmitted,
		"violations":           violations,
		"violations_unsourced": violationsUnsourced,
		"l0_infra_fail_rate":   infraRate,
		"l0_agent_fail_rate":   agentRate,
		"digest_bypass_rate":   digestRate,
		"active_wip_by_role":   activeWipByRole,
		"bottom_runs":          bottomRuns,
		"prune_set":            pruneSet,
		"since":                since.Format(time.RFC3339),
		"until":                untilOut,
	}
	writeJSON(w, http.StatusOK, out)
}

// rollupSum is a metric carried as raw sum and count so clients can re-weight.
type rollupSum struct {
	Sum int64 `json:"sum"`
	N   int64 `json:"n"`
}

func (h *Handler) listMmxRunScores(w http.ResponseWriter, r *http.Request) {
	wsID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, uuidToString(wsID))
	if !ok {
		return
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxMmxRunScoreListLimit {
		limit = maxMmxRunScoreListLimit
	}
	// M-1278: parseUUID panics on non-UUID input (500). Accept an issue UUID
	// or a human identifier (e.g. M-1278), resolved like the intake routes.
	var issueID pgtype.UUID
	if v := r.URL.Query().Get("issue_id"); v != "" {
		if u, err := util.ParseUUID(v); err == nil {
			issueID = u
		} else {
			issue, ok := h.loadIssueForUser(w, r, v)
			if !ok {
				return
			}
			issueID = issue.ID
		}
	}
	var issueIDs []pgtype.UUID
	if raw := batchUUIDQueryValues(r, "issue_ids"); len(raw) > 0 {
		parsed, ok := parseUUIDSliceOrBadRequest(w, raw, "issue_ids")
		if !ok {
			return
		}
		issueIDs = parsed
	}
	var taskIDs []pgtype.UUID
	if raw := batchUUIDQueryValues(r, "task_ids"); len(raw) > 0 {
		parsed, ok := parseUUIDSliceOrBadRequest(w, raw, "task_ids")
		if !ok {
			return
		}
		taskIDs = parsed
	}
	var role *string
	if v := r.URL.Query().Get("role"); v != "" {
		role = &v
	}
	var tier *string
	if v := r.URL.Query().Get("complexity"); v != "" {
		tier = &v
	}
	since := time.Time{}
	if v := r.URL.Query().Get("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			since = t
		}
	}
	var sinceTS pgtype.Timestamptz
	if !since.IsZero() {
		sinceTS = pgtype.Timestamptz{Time: since, Valid: true}
	}
	var roleText pgtype.Text
	if role != nil {
		roleText = pgtype.Text{String: *role, Valid: true}
	}
	var tierText pgtype.Text
	if tier != nil {
		tierText = pgtype.Text{String: *tier, Valid: true}
	}
	summaryOnly := r.URL.Query().Get("summary_only") != "false"
	out := make([]map[string]any, 0)
	if summaryOnly {
		rows, err := h.Queries.ListMmxRunScoreSummaries(r.Context(), db.ListMmxRunScoreSummariesParams{
			WorkspaceID:      wsID,
			IssueID:          issueID,
			AgentRole:        roleText,
			ComplexityTier:   tierText,
			Since:            sinceTS,
			HiddenProjectIds: hidden.Param(),
			IssueIds:         issueIDs,
			TaskIds:          taskIDs,
			LimitCount:       int32(limit),
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "list failed")
			return
		}
		out = make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			out = append(out, map[string]any{
				"task_id":          uuidToString(row.TaskID),
				"issue_id":         uuidToStringPtr(row.IssueID),
				"workspace_id":     uuidToString(row.WorkspaceID),
				"agent_role":       nullableText(row.AgentRole),
				"model_quality":    nullableText(row.ModelQuality),
				"complexity_tier":  nullableText(row.ComplexityTier),
				"raw_score":        nullableInt4(row.RawScore),
				"base_score":       nullableInt4(row.RawScore),
				"retro_adjustment": nullableInt4(row.RetroAdjustment),
				"adjusted_score":   adjustedScore(row.RawScore, row.RetroAdjustment),
				"expected_score":   nullableInt4(row.ExpectedScore),
				"harness_lift":     nullableInt4(row.HarnessLift),
				"model_adj_score":  nullableInt4(row.ModelAdjScore),
				"model_fit":        nullableText(row.ModelFit),
				"infra_failure":    row.InfraFailure,
				"identity_score":   nullableInt4(row.IdentityScore),
				"created_at":       row.CreatedAt.Time.Format(time.RFC3339),
			})
		}
	} else {
		rows, err := h.Queries.ListMmxRunScoreDetails(r.Context(), db.ListMmxRunScoreDetailsParams{
			WorkspaceID:      wsID,
			IssueID:          issueID,
			AgentRole:        roleText,
			ComplexityTier:   tierText,
			Since:            sinceTS,
			HiddenProjectIds: hidden.Param(),
			IssueIds:         issueIDs,
			TaskIds:          taskIDs,
			LimitCount:       int32(limit),
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "list failed")
			return
		}
		out = make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			// M-1278: the columns are jsonb ([]byte); emitting them raw
			// base64-encodes them. json.RawMessage embeds the JSON as-is.
			out = append(out, map[string]any{
				"task_id":                uuidToString(row.TaskID),
				"issue_id":               uuidToStringPtr(row.IssueID),
				"workspace_id":           uuidToString(row.WorkspaceID),
				"agent_role":             nullableText(row.AgentRole),
				"model_quality":          nullableText(row.ModelQuality),
				"complexity_tier":        nullableText(row.ComplexityTier),
				"raw_score":              nullableInt4(row.RawScore),
				"base_score":             nullableInt4(row.RawScore),
				"retro_adjustment":       nullableInt4(row.RetroAdjustment),
				"adjusted_score":         adjustedScore(row.RawScore, row.RetroAdjustment),
				"expected_score":         nullableInt4(row.ExpectedScore),
				"harness_lift":           nullableInt4(row.HarnessLift),
				"model_adj_score":        nullableInt4(row.ModelAdjScore),
				"model_fit":              nullableText(row.ModelFit),
				"infra_failure":          row.InfraFailure,
				"identity_score":         nullableInt4(row.IdentityScore),
				"created_at":             row.CreatedAt.Time.Format(time.RFC3339),
				"tools_used_json":        json.RawMessage(row.ToolsUsedJson),
				"identity_behavior_json": json.RawMessage(row.IdentityBehaviorJson),
				"total_tool_calls":       nullableInt4(row.TotalToolCalls),
				"tool_error_rate":        nullableFloat8(row.ToolErrorRate),
				"skills_injected":        nullableInt4(row.SkillsInjected),
				"skills_loaded":          nullableInt4(row.SkillsLoaded),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"run_scores": out, "count": len(out)})
}

func (h *Handler) skillToolUsage(w http.ResponseWriter, r *http.Request) {
	wsID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, uuidToString(wsID))
	if !ok {
		return
	}
	since, until, err := parseMmxMetricsWindow(r, 30*24*time.Hour)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, err := h.Queries.SkillToolUsage(r.Context(), db.SkillToolUsageParams{
		WorkspaceID:      wsID,
		Since:            pgtype.Timestamptz{Time: since, Valid: true},
		Until:            until,
		HiddenProjectIds: hidden.Param(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "usage failed")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{"kind": row.Kind, "name": row.Name, "runs": row.Runs})
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage": out})
}

func uuidToStringPtr(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return uuidToString(u)
}

func timestamptzString(t pgtype.Timestamptz) string {
	if !t.Valid {
		return ""
	}
	return t.Time.Format(time.RFC3339)
}

// batchUUIDQueryValues flattens repeated and comma-separated values of a
// query parameter (e.g. ?issue_ids=a,b&issue_ids=c) into one list for
// parseUUIDSliceOrBadRequest.
func batchUUIDQueryValues(r *http.Request, name string) []string {
	var out []string
	for _, v := range r.URL.Query()[name] {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// nullableInt8 / nullableInt4 / nullableFloat8 / nullableText / nullableBool
// render a nullable column as JSON null when it was never sourced.
func nullableInt8(v pgtype.Int8) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

// adjustedScore is base + retro adjustment, NULL while the run is unscored.
func adjustedScore(raw, retro pgtype.Int4) any {
	if !raw.Valid {
		return nil
	}
	adj := raw.Int32
	if retro.Valid {
		adj += retro.Int32
	}
	return adj
}

func nullableInt4(v pgtype.Int4) any {
	if !v.Valid {
		return nil
	}
	return v.Int32
}

func nullableFloat8(v pgtype.Float8) any {
	if !v.Valid {
		return nil
	}
	return v.Float64
}

func nullableText(v pgtype.Text) any {
	if !v.Valid {
		return nil
	}
	return v.String
}

func nullableBool(v pgtype.Bool) any {
	if !v.Valid {
		return nil
	}
	return v.Bool
}

// int8Param maps an optional expected value onto a nullable parameter.
func int8Param(v *int64) pgtype.Int8 {
	if v == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}
