package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	contextSummaryMaxChars      = 6000
	contextSummaryMaxBodyBytes  = 64 << 10
	contextSummaryMaxFactRunes  = 200
	contextSummaryMaxModelRunes = 60
)

type ContextSummaryPayload struct {
	SummaryMD          string   `json:"summary_md"`
	WatermarkAt        string   `json:"watermark_at"`
	Model              string   `json:"model"`
	NewerCommentCount  int      `json:"newer_comment_count"`
	AuthoritativeFacts []string `json:"authoritative_facts"`
	WatermarkItemID    string   `json:"watermark_item_id,omitempty"`
	SourceCount        int      `json:"source_count,omitempty"`
}

type contextSummaryResponse struct {
	ID                 string   `json:"id,omitempty"`
	WorkspaceID        string   `json:"workspace_id,omitempty"`
	ScopeType          string   `json:"scope_type"`
	ScopeID            string   `json:"scope_id"`
	SummaryMD          string   `json:"summary_md"`
	WatermarkItemID    string   `json:"watermark_item_id,omitempty"`
	WatermarkAt        string   `json:"watermark_at"`
	SourceCount        int      `json:"source_count"`
	Model              string   `json:"model"`
	CreatedAt          string   `json:"created_at,omitempty"`
	UpdatedAt          string   `json:"updated_at,omitempty"`
	NewerCommentCount  int      `json:"newer_comment_count"`
	AuthoritativeFacts []string `json:"authoritative_facts,omitempty"`
}

type contextSummaryCandidate struct {
	IssueID       string `json:"issue_id"`
	TotalComments int64  `json:"total_comments"`
	NewComments   int64  `json:"new_comments"`
	NewChars      int64  `json:"new_chars"`
}

type contextSummaryUpsertRequest struct {
	SummaryMD       string `json:"summary_md"`
	WatermarkItemID string `json:"watermark_item_id"`
	WatermarkAt     string `json:"watermark_at"`
	SourceCount     int    `json:"source_count"`
	Model           string `json:"model"`
}

// contextSummaryScope validates the route's discriminator and id. "thread" is
// deliberately 404 until M-1062 defines who may read/write a thread digest;
// a malformed discriminator is a 400.
func contextSummaryScope(w http.ResponseWriter, r *http.Request) (string, pgtype.UUID, bool) {
	scopeType := chi.URLParam(r, "scope_type")
	switch scopeType {
	case "issue":
	case "thread":
		writeError(w, http.StatusNotFound, "context summary scope not available")
		return "", pgtype.UUID{}, false
	default:
		writeError(w, http.StatusBadRequest, "invalid scope_type")
		return "", pgtype.UUID{}, false
	}
	scopeID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "scope_id"), "scope_id")
	if !ok {
		return "", pgtype.UUID{}, false
	}
	return scopeType, scopeID, true
}

// requireContextSummaryIssue answers a hidden or missing issue exactly like an
// absent digest: a private-project id must not confirm that a row exists.
func (h *Handler) requireContextSummaryIssue(w http.ResponseWriter, r *http.Request, wsID, issueID pgtype.UUID) bool {
	if !h.requireIssueIDVisible(w, r, uuidToString(wsID), issueID, http.StatusNotFound, "context summary not found") {
		return false
	}
	if _, err := h.Queries.GetIssueInWorkspace(r.Context(), db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: wsID}); err != nil {
		writeError(w, http.StatusNotFound, "context summary not found")
		return false
	}
	return true
}

// requireContextSummaryWriter keeps advisory prose out of cold-start prompts
// unless the caller is a workspace owner/admin or a management agent
// (Orchestrator/Lead). Agent callers resolve through the task/agent token the
// auth middleware stamped, never through a client-supplied header.
func (h *Handler) requireContextSummaryWriter(w http.ResponseWriter, r *http.Request, wsID pgtype.UUID) bool {
	userID, ok := requireUserID(w, r)
	if !ok {
		return false
	}
	workspaceID := uuidToString(wsID)
	actorType, actorID := h.resolveActor(r, userID, workspaceID)
	if actorType == "agent" {
		agentUUID, err := util.ParseUUID(actorID)
		if err == nil {
			agent, err := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{ID: agentUUID, WorkspaceID: wsID})
			if err == nil && (canonicalTierRole(agent.Role.String) == "management" || canonicalTierRole(agent.TierRole.String) == "management") {
				return true
			}
		}
		writeError(w, http.StatusForbidden, "insufficient permissions")
		return false
	}
	_, ok = h.requireWorkspaceRole(w, r, workspaceID, "workspace not found", "owner", "admin")
	return ok
}

// compactContextSummaryText renders one line of bounded length. Advisory
// content lands in a prompt as a bullet, so an embedded newline must not be
// able to break out of that line, and one long decision must not crowd out the
// rest of the digest.
func compactContextSummaryText(value string, maxRunes int) string {
	value = strings.Join(strings.Fields(value), " ")
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	runes := []rune(value)
	return string(runes[:maxRunes-1]) + "…"
}

func (h *Handler) contextSummaryCandidates(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, uuidToString(ws))
	if !ok {
		return
	}
	q := r.URL.Query()
	minComments := queryIntDefault(q.Get("min_comments"), 8)
	minChars := queryIntDefault(q.Get("min_chars"), 12000)
	activeHours := queryIntDefault(q.Get("active_hours"), 72)
	limit := queryIntDefault(q.Get("limit"), 20)
	if minComments < 1 {
		minComments = 8
	}
	if minChars < 1 {
		minChars = 12000
	}
	if activeHours < 1 {
		activeHours = 72
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows, err := h.Queries.ListStaleIssueSummaryCandidates(r.Context(), db.ListStaleIssueSummaryCandidatesParams{
		WorkspaceID:      ws,
		MinComments:      int32(minComments),
		MinChars:         int32(minChars),
		ActiveHours:      int32(activeHours),
		LimitCount:       int32(limit),
		HiddenProjectIds: hidden.Param(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load candidates")
		return
	}
	out := make([]contextSummaryCandidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, contextSummaryCandidate{
			IssueID:       uuidToString(row.IssueID),
			TotalComments: row.TotalComments,
			NewComments:   row.NewComments,
			NewChars:      row.NewChars,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) contextSummaryGet(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	scopeType, scopeID, ok := contextSummaryScope(w, r)
	if !ok {
		return
	}
	if !h.requireContextSummaryIssue(w, r, ws, scopeID) {
		return
	}
	row, err := h.Queries.GetMmxContextSummary(r.Context(), db.GetMmxContextSummaryParams{
		WorkspaceID: ws,
		ScopeType:   scopeType,
		ScopeID:     scopeID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "context summary not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load context summary")
		return
	}
	newer := 0
	if c, err := h.Queries.CountCommentsSinceWatermark(r.Context(), db.CountCommentsSinceWatermarkParams{
		IssueID:     scopeID,
		WorkspaceID: ws,
		CreatedAt:   row.WatermarkAt,
	}); err == nil {
		newer = int(c)
	}
	writeJSON(w, http.StatusOK, contextSummaryResponse{
		ID:                 uuidToString(row.ID),
		WorkspaceID:        uuidToString(row.WorkspaceID),
		ScopeType:          row.ScopeType,
		ScopeID:            uuidToString(row.ScopeID),
		SummaryMD:          row.SummaryMd,
		WatermarkItemID:    uuidToString(row.WatermarkItemID),
		WatermarkAt:        row.WatermarkAt.Time.UTC().Format(time.RFC3339),
		SourceCount:        int(row.SourceCount),
		Model:              row.Model,
		CreatedAt:          row.CreatedAt.Time.UTC().Format(time.RFC3339),
		UpdatedAt:          row.UpdatedAt.Time.UTC().Format(time.RFC3339),
		NewerCommentCount:  newer,
		AuthoritativeFacts: h.contextSummaryFacts(r, ws, scopeID),
	})
}

func (h *Handler) contextSummaryPut(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	scopeType, scopeID, ok := contextSummaryScope(w, r)
	if !ok {
		return
	}
	if !h.requireContextSummaryWriter(w, r, ws) || !h.requireContextSummaryIssue(w, r, ws, scopeID) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, contextSummaryMaxBodyBytes)
	var req contextSummaryUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.SummaryMD == "" {
		writeError(w, http.StatusBadRequest, "summary_md is required")
		return
	}
	if utf8.RuneCountInString(req.SummaryMD) > contextSummaryMaxChars {
		writeError(w, http.StatusBadRequest, "summary_md exceeds 6000 chars")
		return
	}
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "model is required")
		return
	}
	if utf8.RuneCountInString(req.Model) > contextSummaryMaxModelRunes {
		writeError(w, http.StatusBadRequest, "model is too long")
		return
	}
	if req.SourceCount < 0 {
		writeError(w, http.StatusBadRequest, "source_count must not be negative")
		return
	}
	watermarkAt, err := time.Parse(time.RFC3339, req.WatermarkAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid watermark_at")
		return
	}
	var watermarkItemID pgtype.UUID
	if req.WatermarkItemID != "" {
		watermarkItemID, ok = parseUUIDOrBadRequest(w, req.WatermarkItemID, "watermark_item_id")
		if !ok {
			return
		}
	}
	row, err := h.Queries.UpsertMmxContextSummary(r.Context(), db.UpsertMmxContextSummaryParams{
		WorkspaceID:     ws,
		ScopeType:       scopeType,
		ScopeID:         scopeID,
		SummaryMd:       req.SummaryMD,
		WatermarkItemID: watermarkItemID,
		WatermarkAt:     pgtype.Timestamptz{Time: watermarkAt.UTC(), Valid: true},
		SourceCount:     int32(req.SourceCount),
		Model:           req.Model,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to upsert context summary")
		return
	}
	writeJSON(w, http.StatusOK, contextSummaryResponse{
		ID:                uuidToString(row.ID),
		WorkspaceID:       uuidToString(row.WorkspaceID),
		ScopeType:         row.ScopeType,
		ScopeID:           uuidToString(row.ScopeID),
		SummaryMD:         row.SummaryMd,
		WatermarkItemID:   uuidToString(row.WatermarkItemID),
		WatermarkAt:       row.WatermarkAt.Time.UTC().Format(time.RFC3339),
		SourceCount:       int(row.SourceCount),
		Model:             row.Model,
		CreatedAt:         row.CreatedAt.Time.UTC().Format(time.RFC3339),
		UpdatedAt:         row.UpdatedAt.Time.UTC().Format(time.RFC3339),
		NewerCommentCount: 0,
	})
}

func (h *Handler) contextSummaryDelete(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	_, scopeID, ok := contextSummaryScope(w, r)
	if !ok {
		return
	}
	if !h.requireContextSummaryWriter(w, r, ws) || !h.requireContextSummaryIssue(w, r, ws, scopeID) {
		return
	}
	if err := deleteMmxContextSummaryForIssue(r.Context(), h.Queries, ws, scopeID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete context summary")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) contextSummaryFacts(r *http.Request, ws pgtype.UUID, issueID pgtype.UUID) []string {
	facts := []string{}
	issue, err := h.Queries.GetIssueInWorkspace(r.Context(), db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: ws})
	if err != nil {
		return facts
	}
	facts = append(facts, "status="+compactContextSummaryText(issue.Status, contextSummaryMaxFactRunes))
	if issue.AssigneeID.Valid {
		facts = append(facts, "assignee_id="+uuidToString(issue.AssigneeID))
		if issue.AssigneeType.Valid {
			facts = append(facts, "assignee_type="+compactContextSummaryText(issue.AssigneeType.String, contextSummaryMaxFactRunes))
		}
	} else {
		facts = append(facts, "assignee=unassigned")
	}
	if prs, err := h.Queries.ListPullRequestsByIssue(r.Context(), issueID); err == nil {
		for _, pr := range prs {
			line := "pr=" + compactContextSummaryText(pr.HtmlUrl, contextSummaryMaxFactRunes)
			if pr.State != "" {
				line += " state=" + compactContextSummaryText(pr.State, 40)
			}
			if pr.HeadSha != "" {
				line += " sha=" + compactContextSummaryText(pr.HeadSha, 40)
			}
			facts = append(facts, line)
		}
	}
	// Superseded records are history, not current decisions: showing them as
	// live guidance defeats the whole point of a decision ledger.
	if recs, err := h.Queries.ListCurrentIssueDecisionRecords(r.Context(), db.ListCurrentIssueDecisionRecordsParams{
		WorkspaceID: ws,
		IssueID:     issueID,
	}); err == nil {
		for _, rec := range recs {
			facts = append(facts, "decision="+compactContextSummaryText(rec.Decided, contextSummaryMaxFactRunes))
		}
	}
	if children, err := h.Queries.ListChildIssues(r.Context(), issueID); err == nil {
		counts := map[int]int{}
		for _, child := range children {
			stage := 0
			if child.Stage.Valid {
				stage = int(child.Stage.Int32)
			}
			counts[stage]++
		}
		stages := make([]int, 0, len(counts))
		for stage := range counts {
			stages = append(stages, stage)
		}
		sort.Ints(stages)
		for _, stage := range stages {
			label := "unassigned"
			if stage > 0 {
				label = strconv.Itoa(stage)
			}
			facts = append(facts, "sub_issues_stage_"+label+"="+strconv.Itoa(counts[stage]))
		}
	}
	return facts
}

func queryIntDefault(raw string, def int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

// populateClaimContextSummary injects the M-1060 digest on cold starts only.
// Warm resumed sessions never receive advisory prose.
func (h *Handler) populateClaimContextSummary(r *http.Request, task *db.AgentTaskQueue, resp *AgentTaskResponse) {
	if !task.IssueID.Valid || resp.PriorSessionID != "" || !featureflags.MmxContextSummaryEnabled(r.Context(), h.FeatureFlags) {
		return
	}
	wsID, _ := util.ParseUUID(resp.WorkspaceID)
	row, err := h.Queries.GetMmxContextSummary(r.Context(), db.GetMmxContextSummaryParams{
		WorkspaceID: wsID,
		ScopeType:   "issue",
		ScopeID:     task.IssueID,
	})
	if err != nil {
		return
	}
	newer := 0
	if c, err := h.Queries.CountCommentsSinceWatermark(r.Context(), db.CountCommentsSinceWatermarkParams{
		IssueID:     task.IssueID,
		WorkspaceID: wsID,
		CreatedAt:   row.WatermarkAt,
	}); err == nil {
		newer = int(c)
	}
	resp.ContextSummary = &ContextSummaryPayload{
		SummaryMD:          row.SummaryMd,
		WatermarkAt:        row.WatermarkAt.Time.UTC().Format(time.RFC3339),
		Model:              compactContextSummaryText(row.Model, contextSummaryMaxModelRunes),
		NewerCommentCount:  newer,
		AuthoritativeFacts: h.contextSummaryFacts(r, wsID, task.IssueID),
		WatermarkItemID:    uuidToString(row.WatermarkItemID),
		SourceCount:        int(row.SourceCount),
	}
}

// deleteMmxContextSummaryForIssue removes an issue's digest before the issue
// row goes away. There is deliberately no FK, so the cleanup is explicit.
func deleteMmxContextSummaryForIssue(ctx context.Context, q *db.Queries, wsID, issueID pgtype.UUID) error {
	if err := q.DeleteMmxRunScoreFailuresByIssue(ctx, issueID); err != nil {
		return err
	}
	if err := q.DeleteMmxRetroEventsByIssue(ctx, issueID); err != nil {
		return err
	}
	if err := q.DeleteMmxRunScoresByIssue(ctx, issueID); err != nil {
		return err
	}
	if err := q.DeleteMmxTaskIntakeByIssue(ctx, issueID); err != nil {
		return err
	}
	return q.DeleteMmxContextSummary(ctx, db.DeleteMmxContextSummaryParams{
		WorkspaceID: wsID,
		ScopeType:   "issue",
		ScopeID:     issueID,
	})
}

// deleteWorkspaceContextSummaries runs inside workspace teardown, immediately
// before the upstream leaf-data sweep; the manifest alone does not delete rows.
func deleteWorkspaceContextSummaries(ctx context.Context, q *db.Queries, wsID pgtype.UUID) error {
	if err := q.DeleteMmxContextSummariesByWorkspace(ctx, wsID); err != nil {
		return err
	}
	// M-1240: explicit cleanup for fork-owned tables (application layer,
	// per the no-FK migration rule).
	if err := q.DeleteMmxRunScoresByWorkspace(ctx, wsID); err != nil {
		return err
	}
	if err := q.DeleteMmxTaskIntakesByWorkspace(ctx, wsID); err != nil {
		return err
	}
	if err := q.DeleteMmxRunScoreFailuresByWorkspace(ctx, wsID); err != nil {
		return err
	}
	if err := q.DeleteMmxRetroEventsByWorkspace(ctx, wsID); err != nil {
		return err
	}
	return q.DeleteWorkspaceLeafData(ctx, wsID)
}

// RequireMmxContextSummary gates the context-summary routes (mmx_context_summary).
func (h *Handler) RequireMmxContextSummary(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxContextSummaryEnabled, next)
}

// RegisterContextSummaryRoutes registers M-1060 routes on a workspace router.
func (h *Handler) RegisterContextSummaryRoutes(r chi.Router) {
	r.With(h.RequireMmxContextSummary).Get("/mmx/context-summaries/candidates", h.contextSummaryCandidates)
	r.With(h.RequireMmxContextSummary).Get("/mmx/context-summaries/{scope_type}/{scope_id}", h.contextSummaryGet)
	r.With(h.RequireMmxContextSummary).Put("/mmx/context-summaries/{scope_type}/{scope_id}", h.contextSummaryPut)
	r.With(h.RequireMmxContextSummary).Delete("/mmx/context-summaries/{scope_type}/{scope_id}", h.contextSummaryDelete)
}
