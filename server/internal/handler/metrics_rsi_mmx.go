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
		"complexity_tier":       row.ComplexityTier,
		"complexity_score":      row.ComplexityScore,
		"scope_repos":           row.ScopeRepos,
		"scope_layer":           row.ScopeLayer,
		"scope_ac_count":        row.ScopeAcCount,
		"scope_est_files":       row.ScopeEstFiles,
		"expected_worktime_min": row.ExpectedWorktimeMin,
		"expected_eff_tokens":   nullableInt8(row.ExpectedEffTokens),
		"expected_turns":        row.ExpectedTurns,
		"expected_handoffs":     row.ExpectedHandoffs,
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
		ComplexityTier:      in.ComplexityTier,
		ComplexityScore:     in.ComplexityScore,
		ScopeRepos:          in.ScopeRepos,
		ScopeLayer:          in.ScopeLayer,
		ScopeAcCount:        int32(in.ScopeACCount),
		ScopeEstFiles:       int32(in.ScopeEstFiles),
		ExpectedWorktimeMin: in.ExpectedWorktimeMin,
		ExpectedEffTokens:   int8Param(in.ExpectedEffTokens),
		ExpectedTurns:       int32(in.ExpectedTurns),
		ExpectedHandoffs:    int32(in.ExpectedHandoffs),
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
	writeJSON(w, http.StatusOK, map[string]any{"id": uuidToString(row.ID), "complexity_tier": row.ComplexityTier})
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
	now := time.Now()
	since := now.Add(-24 * time.Hour)
	if v := r.URL.Query().Get("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			since = t
		}
	}
	until := now
	if v := r.URL.Query().Get("until"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			until = t
		}
	}
	view := r.URL.Query().Get("view")
	if view == "" {
		view = "summary"
	}

	baseParams := func() (pgtype.Timestamptz, pgtype.Timestamptz) {
		return pgtype.Timestamptz{Time: since, Valid: true}, pgtype.Timestamptz{Time: until, Valid: true}
	}
	sinceTS, untilTS := baseParams()

	if view == "cells" {
		cells, err := h.Queries.RsiCellStats(r.Context(), db.RsiCellStatsParams{
			WorkspaceID:      wsID,
			Since:            sinceTS,
			Until:            untilTS,
			HiddenProjectIds: hidden.Param(),
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "rollup failed")
			return
		}
		outCells := make([]map[string]any, 0, len(cells))
		for _, c := range cells {
			outCells = append(outCells, map[string]any{
				"complexity_tier": c.ComplexityTier,
				"agent_role":      c.AgentRole,
				"quality_bucket":  c.QualityBucket,
				"metrics": map[string]any{
					"raw_score":            map[string]any{"sum": c.RawSum, "n": c.RawN},
					"lift":                 map[string]any{"sum": c.LiftSum, "n": c.LiftN},
					"adjusted_score":       map[string]any{"sum": c.AdjustedSum, "n": c.AdjustedN},
					"worktime_ratio":       map[string]any{"sum": c.WorktimeRatioSum, "n": c.WorktimeRatioN},
					"cost_per_complexity":  map[string]any{"sum": c.CostPerComplexitySum, "n": c.CostPerComplexityN},
					"turns_ratio":          map[string]any{"sum": c.TurnsRatioSum, "n": c.TurnsRatioN},
					"identity_score":       map[string]any{"sum": c.IdentityScoreSum, "n": c.IdentityScoreN},
					"first_pass_clean":     map[string]any{"sum": c.FirstPassCleanSum, "n": c.FirstPassCleanN},
				},
				"counts": map[string]any{
					"runs":            c.Runs,
					"infra_failures":  c.InfraFailures,
					"agent_failures":  c.AgentFailures,
					"fast_path_runs":  c.FastPathRuns,
				},
			})
		}

		// per role skills
		injected, _ := h.Queries.RsiInjectedSkillsByRole(r.Context(), db.RsiInjectedSkillsByRoleParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
		loaded, _ := h.Queries.RsiLoadedSkillsByRole(r.Context(), db.RsiLoadedSkillsByRoleParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
		skillsByRole := map[string]map[string]*struct {
			injected int64
			loaded   int64
		}{}
		_ = skillsByRole
		type skillAgg struct {
			injected int64
			loaded   int64
		}
		skillMap := map[string]map[string]*skillAgg{}
		for _, row := range injected {
			if skillMap[row.AgentRole] == nil {
				skillMap[row.AgentRole] = map[string]*skillAgg{}
			}
			if skillMap[row.AgentRole][row.Name] == nil {
				skillMap[row.AgentRole][row.Name] = &skillAgg{}
			}
			skillMap[row.AgentRole][row.Name].injected = row.Runs
		}
		for _, row := range loaded {
			if skillMap[row.AgentRole] == nil {
				skillMap[row.AgentRole] = map[string]*skillAgg{}
			}
			if skillMap[row.AgentRole][row.Name] == nil {
				skillMap[row.AgentRole][row.Name] = &skillAgg{}
			}
			skillMap[row.AgentRole][row.Name].loaded = row.Runs
		}
		skillsOut := map[string][]map[string]any{}
		for role, m := range skillMap {
			for name, agg := range m {
				skillsOut[role] = append(skillsOut[role], map[string]any{
					"name":          name,
					"injected_runs": agg.injected,
					"loaded_runs":   agg.loaded,
				})
			}
		}

		// mcp servers
		attached, _ := h.Queries.RsiAttachedMCPByRole(r.Context(), db.RsiAttachedMCPByRoleParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
		used, _ := h.Queries.RsiUsedMCPByRole(r.Context(), db.RsiUsedMCPByRoleParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
		type mcpAgg struct {
			attached int64
			used     int64
		}
		mcpMap := map[string]map[string]*mcpAgg{}
		for _, row := range attached {
			if mcpMap[row.AgentRole] == nil {
				mcpMap[row.AgentRole] = map[string]*mcpAgg{}
			}
			if mcpMap[row.AgentRole][row.Name] == nil {
				mcpMap[row.AgentRole][row.Name] = &mcpAgg{}
			}
			mcpMap[row.AgentRole][row.Name].attached = row.Runs
		}
		for _, row := range used {
			if mcpMap[row.AgentRole] == nil {
				mcpMap[row.AgentRole] = map[string]*mcpAgg{}
			}
			if mcpMap[row.AgentRole][row.Name] == nil {
				mcpMap[row.AgentRole][row.Name] = &mcpAgg{}
			}
			mcpMap[row.AgentRole][row.Name].used = row.Runs
		}
		mcpOut := map[string][]map[string]any{}
		for role, m := range mcpMap {
			for name, agg := range m {
				mcpOut[role] = append(mcpOut[role], map[string]any{
					"name":          name,
					"attached_runs": agg.attached,
					"used_runs":     agg.used,
				})
			}
		}

		// context cells
		ctxCells, _ := h.Queries.RsiContextCells(r.Context(), db.RsiContextCellsParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
		contextOut := make([]map[string]any, 0, len(ctxCells))
		for _, c := range ctxCells {
			contextOut = append(contextOut, map[string]any{
				"model_id":            c.ModelID,
				"agent_role":          c.AgentRole,
				"init_context_bucket": c.InitContextBucket,
				"l5_tokens_bucket":    c.L5TokensBucket,
				"lift":                map[string]any{"sum": c.LiftSum, "n": c.LiftN},
			})
		}

		// digest bypass
		dbp, _ := h.Queries.RsiDigestBypass(r.Context(), db.RsiDigestBypassParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
		digestBypass := map[string]any{"sum": dbp.BypassSum, "n": dbp.CheckedN}

		// active wip by role
		wipRows, _ := h.Queries.RsiActiveWipByRole(r.Context(), db.RsiActiveWipByRoleParams{WorkspaceID: wsID, HiddenProjectIds: hidden.Param()})
		activeWip := map[string]any{}
		for _, w := range wipRows {
			activeWip[w.AgentRole] = w.Wip
		}

		// violations
		tagRows, _ := h.Queries.RsiViolationTagCounts(r.Context(), db.RsiViolationTagCountsParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
		identityCounts, _ := h.Queries.RsiIdentityCheckCounts(r.Context(), db.RsiIdentityCheckCountsParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
		checkedTotal := identityCounts.CommentBudgetChecked + identityCounts.HandoffDisciplineChecked + identityCounts.TurnEndLegalChecked
		if checkedTotal == 0 {
			checkedTotal = 0
		}
		// per-tag checked: use total non-infra runs as a proxy
		var totalNonInfra int64
		for _, c := range cells {
			totalNonInfra += c.Runs - c.InfraFailures
		}
		violations := map[string]any{}
		for _, tr := range tagRows {
			violations[tr.Tag.String] = map[string]any{"count": tr.Count, "checked": totalNonInfra}
		}
		// ensure role_drift and unnecessary_handoff present? only if counts
		// Identity tags also derived deterministically from server data:
		// role_drift: Engineer sets done; Orchestrator pushes commits/opens PR.
		// unnecessary_handoff: Architect/Claude Arc assigns a C1 card to Engineer.
		// We surface their counts via the tag rows above when present.

		writeJSON(w, http.StatusOK, map[string]any{
			"view":               "cells",
			"since":              since.Format(time.RFC3339),
			"until":              until.Format(time.RFC3339),
			"cells":              outCells,
			"skills_by_role":     skillsOut,
			"mcp_servers_by_role": mcpOut,
			"context_cells":      contextOut,
			"digest_bypass":      digestBypass,
			"active_wip_by_role": activeWip,
			"violations":         violations,
			"identity_checks":    identityCounts,
		})
		return
	}

	// summary view
	cells, err := h.Queries.RsiCellStats(r.Context(), db.RsiCellStatsParams{
		WorkspaceID:      wsID,
		Since:            sinceTS,
		Until:            untilTS,
		HiddenProjectIds: hidden.Param(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rollup failed")
		return
	}
	var totalRuns, infraFailures, agentFailures, agentRuns int64
	var rawSum, adjSum float64
	byRole := map[string]map[string]any{}
	for _, c := range cells {
		totalRuns += c.Runs
		infraFailures += c.InfraFailures
		agentFailures += c.AgentFailures
		agentRuns += c.Runs - c.InfraFailures
		rawSum += c.RawSum
		adjSum += c.AdjustedSum
		if byRole[c.AgentRole] == nil {
			byRole[c.AgentRole] = map[string]any{
				"runs":            int64(0),
				"infra_failures":  int64(0),
				"agent_failures":  int64(0),
				"raw_sum":         0.0,
				"raw_n":           int64(0),
				"adjusted_sum":    0.0,
				"adjusted_n":      int64(0),
			}
		}
		r := byRole[c.AgentRole]
		r["runs"] = r["runs"].(int64) + c.Runs
		r["infra_failures"] = r["infra_failures"].(int64) + c.InfraFailures
		r["agent_failures"] = r["agent_failures"].(int64) + c.AgentFailures
		r["raw_sum"] = r["raw_sum"].(float64) + c.RawSum
		r["raw_n"] = r["raw_n"].(int64) + c.RawN
		r["adjusted_sum"] = r["adjusted_sum"].(float64) + c.AdjustedSum
		r["adjusted_n"] = r["adjusted_n"].(int64) + c.AdjustedN
	}
	avgRaw, avgAdj := 0.0, 0.0
	// weighted by agent runs (non-infra) using raw_n as weight proxy
	var rawN, adjN int64
	for _, c := range cells {
		rawN += c.RawN
		adjN += c.AdjustedN
	}
	if rawN > 0 {
		avgRaw = rawSum / float64(rawN)
	}
	if adjN > 0 {
		avgAdj = adjSum / float64(adjN)
	}

	bottom, _ := h.Queries.RsiBottomRuns(r.Context(), db.RsiBottomRunsParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
	bottomOut := make([]map[string]any, 0, len(bottom))
	for _, b := range bottom {
		bottomOut = append(bottomOut, map[string]any{
			"task_id":      uuidToString(b.TaskID),
			"issue_id":     uuidToStringPtr(b.IssueID),
			"harness_lift": nullableInt4(b.HarnessLift),
		})
	}

	tagRows, _ := h.Queries.RsiViolationTagCounts(r.Context(), db.RsiViolationTagCountsParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
	violationCounts := map[string]any{}
	for _, tr := range tagRows {
		violationCounts[tr.Tag.String] = tr.Count
	}

	dbp, _ := h.Queries.RsiDigestBypass(r.Context(), db.RsiDigestBypassParams{WorkspaceID: wsID, Since: sinceTS, Until: untilTS, HiddenProjectIds: hidden.Param()})
	// prune_set: top entries by? Use bottom runs? Return empty list placeholder.
	pruneSet := []map[string]any{}

	writeJSON(w, http.StatusOK, map[string]any{
		"view":             "summary",
		"total_runs":       totalRuns,
		"avg_raw_score":    avgRaw,
		"avg_model_adj":    avgAdj,
		"infra_failures":   infraFailures,
		"agent_failures":   agentFailures,
		"agent_runs":       agentRuns,
		"infra_failure_rate": func() float64 {
			if totalRuns == 0 {
				return 0
			}
			return float64(infraFailures) / float64(totalRuns)
		}(),
		"agent_failure_rate": func() float64 {
			if totalRuns == 0 {
				return 0
			}
			return float64(agentFailures) / float64(totalRuns)
		}(),
		"by_role":          byRole,
		"prune_set":        pruneSet,
		"violations":       violationCounts,
		"bottom_runs":      bottomOut,
		"digest_bypass_rate": func() any {
			if dbp.CheckedN == 0 {
				return nil
			}
			return float64(dbp.BypassSum) / float64(dbp.CheckedN)
		}(),
		"since":            since.Format(time.RFC3339),
		"until":            until.Format(time.RFC3339),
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
			"expected_score":  nullableInt4(row.ExpectedScore),
			"harness_lift":    nullableInt4(row.HarnessLift),
			"model_adj_score": nullableInt4(row.ModelAdjScore),
			"model_fit":       nullableText(row.ModelFit),
			"infra_failure":   row.InfraFailure,
			"identity_score":  nullableInt4(row.IdentityScore),
			"created_at":      row.CreatedAt.Time.Format(time.RFC3339),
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
	// Per-skill names from mmx_run_score (M-1280).
	skillNames, err := h.Queries.SkillNameUsage(r.Context(), db.SkillNameUsageParams{
		WorkspaceID:      wsID,
		HiddenProjectIds: hidden.Param(),
	})
	if err == nil {
		for _, sn := range skillNames {
			out = append(out, map[string]any{"kind": "skill", "name": sn.Name, "runs": sn.LoadedRuns, "injected_runs": sn.InjectedRuns, "loaded_runs": sn.LoadedRuns})
		}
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
