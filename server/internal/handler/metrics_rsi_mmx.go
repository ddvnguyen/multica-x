package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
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

// mmxRollupQualityOrder is the fixed order of model-quality buckets in the summary.
var mmxRollupQualityOrder = []string{"low", "mid", "high", "unrated"}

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
	rows, err := h.Queries.RsiRollupCells(r.Context(), db.RsiRollupCellsParams{
		WorkspaceID:      wsID,
		CreatedAt:        pgtype.Timestamptz{Time: since, Valid: true},
		Until:            until,
		HiddenProjectIds: hidden.Param(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rollup failed")
		return
	}
	var untilOut any
	if until.Valid {
		untilOut = until.Time.Format(time.RFC3339)
	}
	if view == "cells" {
		cells := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			cells = append(cells, map[string]any{
				"complexity_tier": row.ComplexityTier,
				"agent_role":      row.AgentRole,
				"quality_bucket":  row.QualityBucket,
				"total_runs":      row.TotalRuns,
				"infra_failures":  row.InfraFailures,
				"agent_runs":      row.AgentRuns,
				"raw_score":       rollupSum{Sum: row.RawScoreSum, N: row.RawScoreN},
				"model_adj_score": rollupSum{Sum: row.ModelAdjSum, N: row.ModelAdjN},
				"adjusted_score":  rollupSum{Sum: row.AdjustedSum, N: row.AdjustedN},
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"cells": cells, "since": since.Format(time.RFC3339), "until": untilOut})
		return
	}

	var total rollupAgg
	byTier := map[string]*rollupAgg{}
	byRole := map[string]*rollupAgg{}
	byQuality := map[string]*rollupAgg{}
	for _, row := range rows {
		cell := rollupAgg{
			TotalRuns: row.TotalRuns, InfraFailures: row.InfraFailures, AgentRuns: row.AgentRuns,
			RawN: row.RawScoreN, RawSum: row.RawScoreSum, AdjN: row.ModelAdjN, AdjSum: row.ModelAdjSum,
			AdjustedN: row.AdjustedN, AdjustedSum: row.AdjustedSum,
		}
		total.merge(cell)
		addRollupStratum(byTier, row.ComplexityTier, cell)
		addRollupStratum(byRole, row.AgentRole, cell)
		addRollupStratum(byQuality, row.QualityBucket, cell)
	}

	tiers := make([]string, 0, len(byTier))
	for k := range byTier {
		tiers = append(tiers, k)
	}
	slices.Sort(tiers)
	byComplexity := make([]map[string]any, 0, len(tiers))
	for _, k := range tiers {
		m := byTier[k].fields()
		m["complexity_tier"] = k
		byComplexity = append(byComplexity, m)
	}

	byQualityOut := make([]map[string]any, 0, len(mmxRollupQualityOrder))
	for _, k := range mmxRollupQualityOrder {
		agg := rollupAgg{}
		if byQuality[k] != nil {
			agg = *byQuality[k]
		}
		m := agg.fields()
		m["quality_bucket"] = k
		byQualityOut = append(byQualityOut, m)
	}

	type roleStratum struct {
		name string
		agg  *rollupAgg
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
		m := rs.agg.fields()
		m["agent_role"] = rs.name
		byRoleOut = append(byRoleOut, m)
	}

	out := total.fields()
	out["by_complexity"] = byComplexity
	out["by_quality"] = byQualityOut
	out["by_role"] = byRoleOut
	out["roles_omitted"] = roleOmitted
	out["since"] = since.Format(time.RFC3339)
	out["until"] = untilOut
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
