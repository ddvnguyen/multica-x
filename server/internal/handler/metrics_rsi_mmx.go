package handler

import (
	"encoding/json"
	"errors"
	"net/http"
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

func (h *Handler) rsiRollup(w http.ResponseWriter, r *http.Request) {
	wsID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, uuidToString(wsID))
	if !ok {
		return
	}
	since := time.Now().Add(-24 * time.Hour)
	if v := r.URL.Query().Get("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			since = t
		}
	}
	// Window is [since, until): until is optional and open-ended when absent.
	until := pgtype.Timestamptz{}
	if v := r.URL.Query().Get("until"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			until = pgtype.Timestamptz{Time: t, Valid: true}
		}
	}
	rows, err := h.Queries.RsiRollup(r.Context(), db.RsiRollupParams{
		WorkspaceID:      wsID,
		CreatedAt:        pgtype.Timestamptz{Time: since, Valid: true},
		Until:            until,
		HiddenProjectIds: hidden.Param(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rollup failed")
		return
	}
	var totalRuns, infraFailures, agentRuns, scoredRawRuns, scoredModelAdjRuns int64
	var rawSum, adjSum float64
	buckets := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		totalRuns += row.TotalRuns
		infraFailures += row.InfraFailures
		agentRuns += row.AgentRuns
		// Weight cross-tier averages strictly by scored runs so infra failures,
		// cancelled runs (NULL raw_score), and uncalibrated tiers (NULL
		// model_adj_score) never dilute or fabricate 0.0 averages.
		var bucketAvgRaw, bucketAvgAdj *float64
		if row.AvgRawScore.Valid && row.ScoredRawRuns > 0 {
			if f, err := row.AvgRawScore.Float64Value(); err == nil && f.Valid {
				v := f.Float64
				bucketAvgRaw = &v
				rawSum += v * float64(row.ScoredRawRuns)
				scoredRawRuns += row.ScoredRawRuns
			}
		}
		if row.AvgModelAdj.Valid && row.ScoredModelAdjRuns > 0 {
			if f, err := row.AvgModelAdj.Float64Value(); err == nil && f.Valid {
				v := f.Float64
				bucketAvgAdj = &v
				adjSum += v * float64(row.ScoredModelAdjRuns)
				scoredModelAdjRuns += row.ScoredModelAdjRuns
			}
		}
		buckets = append(buckets, map[string]any{
			"complexity_tier": nullableText(row.ComplexityTier),
			"total_runs":      row.TotalRuns,
			"avg_raw_score":   bucketAvgRaw,
			"avg_model_adj":   bucketAvgAdj,
			"infra_failures":  row.InfraFailures,
			"agent_runs":      row.AgentRuns,
		})
	}
	var avgRaw, avgAdj *float64
	if scoredRawRuns > 0 {
		v := rawSum / float64(scoredRawRuns)
		avgRaw = &v
	}
	if scoredModelAdjRuns > 0 {
		v := adjSum / float64(scoredModelAdjRuns)
		avgAdj = &v
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total_runs":     totalRuns,
		"avg_raw_score":  avgRaw,
		"avg_model_adj":  avgAdj,
		"infra_failures": infraFailures,
		"agent_runs":     agentRuns,
		"by_complexity":  buckets,
		"since":          since.Format(time.RFC3339),
	})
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
	rows, err := h.Queries.ListMmxRunScores(r.Context(), db.ListMmxRunScoresParams{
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
	summaryOnly := r.URL.Query().Get("summary_only") != "false"
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		m := map[string]any{
			"task_id":         uuidToString(row.TaskID),
			"issue_id":        uuidToStringPtr(row.IssueID),
			"workspace_id":    uuidToString(row.WorkspaceID),
			"agent_role":      nullableText(row.AgentRole),
			"model_quality":   nullableText(row.ModelQuality),
			"complexity_tier": nullableText(row.ComplexityTier),
			"raw_score":       nullableInt4(row.RawScore),
			// base_score is the unadjusted score; retro_adjustment is the issue's
			// cumulative retro value carried on this row (0 on other rows of the
			// issue); adjusted_score is base + retro, NULL while unscored.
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
		}
		if !summaryOnly {
			// M-1278: the columns are jsonb ([]byte); emitting them raw
			// base64-encodes them. json.RawMessage embeds the JSON as-is.
			m["tools_used_json"] = json.RawMessage(row.ToolsUsedJson)
			m["identity_behavior_json"] = json.RawMessage(row.IdentityBehaviorJson)
			m["total_tool_calls"] = nullableInt4(row.TotalToolCalls)
			m["tool_error_rate"] = nullableFloat8(row.ToolErrorRate)
			m["skills_injected"] = nullableInt4(row.SkillsInjected)
			m["skills_loaded"] = nullableInt4(row.SkillsLoaded)
		}
		out = append(out, m)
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
	rows, err := h.Queries.SkillToolUsage(r.Context(), db.SkillToolUsageParams{
		WorkspaceID:      wsID,
		HiddenProjectIds: hidden.Param(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "usage failed")
		return
	}
	out := make([]map[string]any, 0, len(rows)+2)
	for _, row := range rows {
		out = append(out, map[string]any{"kind": row.Kind, "name": row.Name, "runs": row.Runs})
	}
	// Also surface skill injection/load aggregates so the endpoint is not
	// tool-only. Per-skill names are not stored in mmx_run_score yet.
	scores, err := h.Queries.ListMmxRunScores(r.Context(), db.ListMmxRunScoresParams{
		WorkspaceID:      wsID,
		HiddenProjectIds: hidden.Param(),
		LimitCount:       1000,
	})
	if err == nil {
		var injectedRuns, loadedRuns int64
		for _, sc := range scores {
			if sc.SkillsInjected.Valid && sc.SkillsInjected.Int32 > 0 {
				injectedRuns++
			}
			if sc.SkillsLoaded.Valid && sc.SkillsLoaded.Int32 > 0 {
				loadedRuns++
			}
		}
		out = append(out,
			map[string]any{"kind": "skill", "name": "skills_injected", "runs": injectedRuns},
			map[string]any{"kind": "skill", "name": "skills_loaded", "runs": loadedRuns},
		)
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
