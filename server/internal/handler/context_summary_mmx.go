package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const contextSummaryMaxChars = 6000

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

func (h *Handler) contextSummaryCandidates(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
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
		WorkspaceID: ws,
		MinComments: int32(minComments),
		MinChars:    int32(minChars),
		ActiveHours: int32(activeHours),
		LimitCount:  int32(limit),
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
	scopeType := chi.URLParam(r, "scope_type")
	if scopeType == "" {
		scopeType = chi.URLParam(r, "scopeType")
	}
	if scopeType != "issue" && scopeType != "thread" {
		writeError(w, http.StatusBadRequest, "invalid scope_type")
		return
	}
	scopeIDRaw := chi.URLParam(r, "scope_id")
	if scopeIDRaw == "" {
		scopeIDRaw = chi.URLParam(r, "scopeId")
	}
	scopeID, ok := parseUUIDOrBadRequest(w, scopeIDRaw, "scope_id")
	if !ok {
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
	facts := []string{}
	if scopeType == "issue" {
		// newer comment count
		if c, err := h.Queries.CountCommentsSinceWatermark(r.Context(), db.CountCommentsSinceWatermarkParams{
			IssueID:     scopeID,
			WorkspaceID: ws,
			CreatedAt:   row.WatermarkAt,
		}); err == nil {
			newer = int(c)
		}
		facts = h.contextSummaryFacts(r, ws, scopeID)
	}
	resp := contextSummaryResponse{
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
		AuthoritativeFacts: facts,
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) contextSummaryPut(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	scopeType := chi.URLParam(r, "scope_type")
	if scopeType == "" {
		scopeType = chi.URLParam(r, "scopeType")
	}
	if scopeType != "issue" && scopeType != "thread" {
		writeError(w, http.StatusBadRequest, "invalid scope_type")
		return
	}
	scopeIDRaw := chi.URLParam(r, "scope_id")
	if scopeIDRaw == "" {
		scopeIDRaw = chi.URLParam(r, "scopeId")
	}
	scopeID, ok := parseUUIDOrBadRequest(w, scopeIDRaw, "scope_id")
	if !ok {
		return
	}
	var req contextSummaryUpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.SummaryMD == "" {
		writeError(w, http.StatusBadRequest, "summary_md is required")
		return
	}
	if len(req.SummaryMD) > contextSummaryMaxChars {
		writeError(w, http.StatusBadRequest, "summary_md exceeds 6000 chars")
		return
	}
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "model is required")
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
	resp := contextSummaryResponse{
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
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) contextSummaryFacts(r *http.Request, ws pgtype.UUID, issueID pgtype.UUID) []string {
	facts := []string{}
	issue, err := h.Queries.GetIssueInWorkspace(r.Context(), db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: ws})
	if err != nil {
		return facts
	}
	facts = append(facts, "status="+issue.Status)
	if issue.AssigneeID.Valid {
		facts = append(facts, "assignee_id="+uuidToString(issue.AssigneeID))
		if issue.AssigneeType.Valid {
			facts = append(facts, "assignee_type="+issue.AssigneeType.String)
		}
	} else {
		facts = append(facts, "assignee=unassigned")
	}
	// linked PRs
	if prs, err := h.Queries.ListPullRequestsByIssue(r.Context(), issueID); err == nil {
		for _, pr := range prs {
			facts = append(facts, "pr="+pr.HtmlUrl+" state="+pr.State+" sha="+pr.HeadSha)
		}
	}
	// decision records
	if recs, err := h.Queries.ListIssueDecisionRecords(r.Context(), db.ListIssueDecisionRecordsParams{IssueID: issueID, WorkspaceID: ws}); err == nil {
		for _, rec := range recs {
			facts = append(facts, "decision="+rec.Decided)
		}
	}
	// sub-issue counts
	if children, err := h.Queries.ListChildIssues(r.Context(), issueID); err == nil {
		facts = append(facts, "sub_issues="+strconv.Itoa(len(children)))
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

// Aliases for compatibility with tests/clients that use varying names.
func (h *Handler) ListContextSummaryCandidates(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryCandidates(w, r)
}
func (h *Handler) GetContextSummary(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryGet(w, r)
}
func (h *Handler) PutContextSummary(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryPut(w, r)
}
func (h *Handler) UpsertContextSummary(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryPut(w, r)
}
func (h *Handler) ListMmxContextSummaryCandidates(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryCandidates(w, r)
}
func (h *Handler) GetMmxContextSummary(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryGet(w, r)
}
func (h *Handler) UpsertMmxContextSummary(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryPut(w, r)
}
func (h *Handler) PutMmxContextSummary(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryPut(w, r)
}
func (h *Handler) ContextSummaryCandidates(w http.ResponseWriter, r *http.Request) {
	h.contextSummaryCandidates(w, r)
}

// populateClaimContextSummary injects the M-1060 digest on cold starts.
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
		Model:              row.Model,
		NewerCommentCount:  newer,
		AuthoritativeFacts: h.contextSummaryFacts(r, wsID, task.IssueID),
		WatermarkItemID:    uuidToString(row.WatermarkItemID),
		SourceCount:         int(row.SourceCount),
	}
}

// RequireMmxContextSummary gates the context-summary routes (mmx_context_summary).
func (h *Handler) RequireMmxContextSummary(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxContextSummaryEnabled, next)
}

// RegisterContextSummaryRoutes registers M-1060 routes on a workspace router.
func (h *Handler) RegisterContextSummaryRoutes(r chi.Router) {
	r.With(h.RequireMmxContextSummary).Get("/mmx/context-summaries/candidates", h.ListContextSummaryCandidates)
	r.With(h.RequireMmxContextSummary).Get("/mmx/context-summaries/{scope_type}/{scope_id}", h.GetContextSummary)
	r.With(h.RequireMmxContextSummary).Put("/mmx/context-summaries/{scope_type}/{scope_id}", h.PutContextSummary)
}
