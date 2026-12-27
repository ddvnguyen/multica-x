package handler

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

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
	wsID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	issueID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "issueId"), "issue_id")
	if !ok {
		return
	}
	if !h.requireIssueIDVisible(w, r, uuidToString(wsID), issueID, http.StatusNotFound, "intake not found") {
		return
	}
	if _, err := h.Queries.GetIssueInWorkspace(r.Context(), db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: wsID}); err != nil {
		writeError(w, http.StatusNotFound, "intake not found")
		return
	}
	row, err := h.Queries.GetMmxTaskIntakeByIssue(r.Context(), issueID)
	if err != nil {
		writeError(w, http.StatusNotFound, "intake not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issue_id":              uuidToString(row.IssueID),
		"complexity_tier":       row.ComplexityTier,
		"complexity_score":      row.ComplexityScore,
		"scope_repos":           row.ScopeRepos,
		"scope_layer":           row.ScopeLayer,
		"scope_ac_count":        row.ScopeAcCount,
		"scope_est_files":       row.ScopeEstFiles,
		"expected_worktime_min": row.ExpectedWorktimeMin,
		"expected_eff_tokens":   row.ExpectedEffTokens,
		"expected_turns":        row.ExpectedTurns,
		"expected_handoffs":     row.ExpectedHandoffs,
		"locked_at":             timestamptzString(row.LockedAt),
		"source":                row.Source,
	})
}

func (h *Handler) putMmxTaskIntake(w http.ResponseWriter, r *http.Request) {
	wsID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	issueID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "issueId"), "issue_id")
	if !ok {
		return
	}
	if !h.requireIssueIDVisible(w, r, uuidToString(wsID), issueID, http.StatusNotFound, "intake not found") {
		return
	}
	if _, err := h.Queries.GetIssueInWorkspace(r.Context(), db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: wsID}); err != nil {
		writeError(w, http.StatusNotFound, "intake not found")
		return
	}
	// Refuse changes once an intake is locked, so agents cannot inflate
	// complexity/budgets after the fact.
	if existing, err := h.Queries.GetMmxTaskIntakeByIssue(r.Context(), issueID); err == nil && existing.LockedAt.Valid {
		writeError(w, http.StatusConflict, "intake is locked")
		return
	}
	var req intakeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	tier := req.ComplexityTier
	if tier == "" {
		if req.Complexity >= 1 && req.Complexity <= 5 {
			tier = "C" + strconv.Itoa(req.Complexity)
		}
	}
	if tier == "" {
		in := service.ComputeIntake(uuidToString(issueID), req.ScopeLayer, req.ScopeACCount, req.ScopeEstFiles, req.ScopeRepos)
		tier = in.ComplexityTier
	}
	if tier == "" {
		tier = "C3"
	}
	in := service.IntakeForTier(tier, uuidToString(issueID), req.ScopeLayer, req.ScopeACCount, req.ScopeEstFiles, req.ScopeRepos)
	locked := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	row, err := h.Queries.UpsertMmxTaskIntake(r.Context(), db.UpsertMmxTaskIntakeParams{
		IssueID:             issueID,
		ComplexityTier:      in.ComplexityTier,
		ComplexityScore:     in.ComplexityScore,
		ScopeRepos:          in.ScopeRepos,
		ScopeLayer:          in.ScopeLayer,
		ScopeAcCount:        int32(in.ScopeACCount),
		ScopeEstFiles:       int32(in.ScopeEstFiles),
		ExpectedWorktimeMin: in.ExpectedWorktimeMin,
		ExpectedEffTokens:   in.ExpectedEffTokens,
		ExpectedTurns:       int32(in.ExpectedTurns),
		ExpectedHandoffs:    int32(in.ExpectedHandoffs),
		LockedAt:            locked,
		Source:              "manual",
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "upsert failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": uuidToString(row.ID), "complexity_tier": row.ComplexityTier})
}

func (h *Handler) rsiRollup(w http.ResponseWriter, r *http.Request) {
	wsID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	since := time.Now().Add(-24 * time.Hour)
	if v := r.URL.Query().Get("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			since = t
		}
	}
	rows, err := h.Queries.RsiRollup(r.Context(), db.RsiRollupParams{WorkspaceID: wsID, CreatedAt: pgtype.Timestamptz{Time: since, Valid: true}})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rollup failed")
		return
	}
	var totalRuns, infraFailures, agentRuns int64
	var rawSum, adjSum float64
	buckets := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		totalRuns += row.TotalRuns
		infraFailures += row.InfraFailures
		agentRuns += row.AgentRuns
		rawSum += row.AvgRawScore * float64(row.TotalRuns)
		adjSum += row.AvgModelAdj * float64(row.TotalRuns)
		buckets = append(buckets, map[string]any{
			"complexity_tier": row.ComplexityTier,
			"total_runs":      row.TotalRuns,
			"avg_raw_score":   row.AvgRawScore,
			"avg_model_adj":   row.AvgModelAdj,
			"infra_failures":  row.InfraFailures,
			"agent_runs":      row.AgentRuns,
		})
	}
	avgRaw, avgAdj := 0.0, 0.0
	if totalRuns > 0 {
		avgRaw = rawSum / float64(totalRuns)
		avgAdj = adjSum / float64(totalRuns)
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
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	var issueID pgtype.UUID
	if v := r.URL.Query().Get("issue_id"); v != "" {
		if u := parseUUID(v); u.Valid {
			issueID = u
		}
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
		WorkspaceID:    wsID,
		IssueID:        issueID,
		AgentRole:      roleText,
		ComplexityTier: tierText,
		Since:          sinceTS,
		LimitCount:     int32(limit),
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
			"agent_role":      row.AgentRole,
			"model_quality":   row.ModelQuality,
			"complexity_tier": row.ComplexityTier,
			"raw_score":       row.RawScore,
			"expected_score":  row.ExpectedScore,
			"harness_lift":    row.HarnessLift,
			"model_adj_score": row.ModelAdjScore,
			"model_fit":       row.ModelFit,
			"infra_failure":   row.InfraFailure,
			"identity_score":  row.IdentityScore,
			"created_at":      row.CreatedAt.Time.Format(time.RFC3339),
		}
		if !summaryOnly {
			m["tools_used_json"] = row.ToolsUsedJson
			m["identity_behavior_json"] = row.IdentityBehaviorJson
			m["total_tool_calls"] = row.TotalToolCalls
			m["tool_error_rate"] = row.ToolErrorRate
			m["skills_injected"] = row.SkillsInjected
			m["skills_loaded"] = row.SkillsLoaded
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
	rows, err := h.Queries.SkillToolUsage(r.Context(), wsID)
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
	scores, err := h.Queries.ListMmxRunScores(r.Context(), db.ListMmxRunScoresParams{WorkspaceID: wsID, LimitCount: 1000})
	if err == nil {
		var injectedRuns, loadedRuns int64
		for _, sc := range scores {
			if sc.SkillsInjected > 0 {
				injectedRuns++
			}
			if sc.SkillsLoaded > 0 {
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
