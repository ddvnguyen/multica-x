package handler

// S1-A1 (M-118): ask/plan HTTP surface.
//
// Agent side (task-token authenticated via the mat_ middleware, which stamps
// X-Task-ID authoritatively): submit an ask, create/write/submit a plan. The
// handlers refuse any task that is not the caller's own running issue task —
// an agent may only park itself.
//
// Human side (RequireHumanActor, like the supplement route): answer an open
// card, verdict an in_review plan, read the issue's open card/plan state for
// the island (M-120).
//
// Business outcomes (card closed, stale revision, plan final, gate refused)
// are 409s with the current value in the body, never 500s — the port of
// team-room's stale_doc_revision / assertDecisionOpen semantics.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// Team-room limits, enforced at the edge (decision-tools.ts @ fefa9c3).
const (
	askMaxQuestions       = 6
	askMaxOptions         = 4
	askMinOptions         = 2
	askPromptLimit        = 300
	askContextLimit       = 1200
	askLabelLimit         = 40
	askDescriptionLimit   = 200
	askAnswerTextLimit    = 2000
	planMaxSections       = 40
	planSectionCharMax    = 20000
	planVerdictNoteMax    = 4000
	planCommentMax        = 4000
	planMaxComments       = 50
	planCommentQuoteMax   = 280 // team-room docQuote's DOC_QUOTE_LIMIT
	planSectionHeadingMax = 300
	// M-709: the opt-in auto-approve deadline bounds; a card defaults to the
	// project/workspace effective timeout when the caller omits the value.
	askTimeoutMinSeconds = 60
	askTimeoutMaxSeconds = 86400
)

// ---- request/response shapes ----

type askOptionRequest struct {
	Label       string `json:"label"`
	Description string `json:"description"`
	Default     bool   `json:"default"`
}

type askQuestionRequest struct {
	Prompt   string             `json:"prompt"`
	Multiple bool               `json:"multiple"`
	Options  []askOptionRequest `json:"options"`
}

type askRequest struct {
	Context        string               `json:"context"`
	TimeoutAction  string               `json:"timeout_action"`
	TimeoutSeconds *int32               `json:"timeout_seconds"`
	Questions      []askQuestionRequest `json:"questions"`
}

type askResponse struct {
	CardID  string `json:"card_id"`
	IssueID string `json:"issue_id"`
	Status  string `json:"status"`
}

type planCreateRequest struct {
	Title   string   `json:"title"`
	Outline []string `json:"outline"`
}

type planSectionRequest struct {
	SectionID string `json:"section_id"`
	Heading   string `json:"heading"`
	Markdown  string `json:"markdown"`
}

type planWriteRequest struct {
	BaseRevision int32              `json:"base_revision"`
	Section      planSectionRequest `json:"section"`
}

type planSubmitRequest struct {
	Revision int32  `json:"revision"`
	Note     string `json:"note"`
}

type planAnswerItem struct {
	Selected []int  `json:"selected"`
	Text     string `json:"text"`
}

type questionAnswerRequest struct {
	Answers []planAnswerItem `json:"answers"`
}

type planVerdictRequest struct {
	Revision int32    `json:"revision"`
	Verdict  string   `json:"verdict"`
	Comments []string `json:"comments"`
	Note     string   `json:"note"`
}

type planResponse struct {
	ID                string          `json:"id"`
	IssueID           string          `json:"issue_id"`
	TaskID            string          `json:"task_id"`
	Title             string          `json:"title"`
	Status            string          `json:"status"`
	Revision          int32           `json:"revision"`
	SubmittedRevision *int32          `json:"submitted_revision,omitempty"`
	Sections          json.RawMessage `json:"sections"`
	ApprovedBy        *string         `json:"approved_by,omitempty"`
	// M-275: the plan page's passage comments, oldest first. Always present (an
	// empty array, never null) so the page renders the same shape either way.
	Comments []planCommentResponse `json:"comments"`
}

// planCommentResponse is one anchored comment as the plan page reads it.
// `delivered_at` is the verdict that sent it; `resolved_at` is the human's
// resolve, which never rewrites the agent's text. `revision` is the plan
// revision the comment was made on (M-348); nil = predates the label.
type planCommentResponse struct {
	ID               string  `json:"id"`
	PlanID           string  `json:"plan_id"`
	SectionID        string  `json:"section_id"`
	Quote            string  `json:"quote"`
	Body             string  `json:"body"`
	ParentCommentID  *string `json:"parent_comment_id,omitempty"`
	AuthorUserID     string  `json:"author_user_id"`
	ResolvedAt       *string `json:"resolved_at,omitempty"`
	ResolvedBy       *string `json:"resolved_by,omitempty"`
	DeliveredAt      *string `json:"delivered_at,omitempty"`
	DeliveredVerdict *string `json:"delivered_verdict,omitempty"`
	Revision         *int32  `json:"revision,omitempty"`
	CreatedAt        string  `json:"created_at"`
}

// planSectionVersionResponse is one accepted write to a section.
type planSectionVersionResponse struct {
	ID         string  `json:"id"`
	SectionID  string  `json:"section_id"`
	Revision   int32   `json:"revision"`
	Heading    string  `json:"heading"`
	Markdown   string  `json:"markdown"`
	WriterType string  `json:"writer_type"`
	WriterID   *string `json:"writer_id,omitempty"`
	CreatedAt  string  `json:"created_at"`
}

func planCommentToResponse(c db.AgentPlanComment) planCommentResponse {
	resp := planCommentResponse{
		ID:           uuidToString(c.ID),
		PlanID:       uuidToString(c.PlanID),
		SectionID:    c.SectionID,
		Quote:        c.Quote,
		Body:         c.Body,
		AuthorUserID: uuidToString(c.AuthorUserID),
		CreatedAt:    c.CreatedAt.Time.UTC().Format(time.RFC3339Nano),
	}
	if c.ParentCommentID.Valid {
		s := uuidToString(c.ParentCommentID)
		resp.ParentCommentID = &s
	}
	if c.ResolvedAt.Valid {
		s := c.ResolvedAt.Time.UTC().Format(time.RFC3339Nano)
		resp.ResolvedAt = &s
	}
	if c.ResolvedBy.Valid {
		s := uuidToString(c.ResolvedBy)
		resp.ResolvedBy = &s
	}
	if c.DeliveredAt.Valid {
		s := c.DeliveredAt.Time.UTC().Format(time.RFC3339Nano)
		resp.DeliveredAt = &s
	}
	if c.DeliveredVerdict.Valid {
		s := c.DeliveredVerdict.String
		resp.DeliveredVerdict = &s
	}
	if c.Revision.Valid {
		v := c.Revision.Int32
		resp.Revision = &v
	}
	return resp
}

func planSectionVersionToResponse(v db.AgentPlanSectionVersion) planSectionVersionResponse {
	resp := planSectionVersionResponse{
		ID:         uuidToString(v.ID),
		SectionID:  v.SectionID,
		Revision:   v.Revision,
		Heading:    v.Heading,
		Markdown:   v.Markdown,
		WriterType: v.WriterType,
		CreatedAt:  v.CreatedAt.Time.UTC().Format(time.RFC3339Nano),
	}
	if v.WriterID.Valid {
		s := uuidToString(v.WriterID)
		resp.WriterID = &s
	}
	return resp
}

type cardQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type cardQuestion struct {
	Prompt   string               `json:"prompt"`
	Multiple bool                 `json:"multiple,omitempty"`
	Options  []cardQuestionOption `json:"options,omitempty"`
}

type cardResponse struct {
	ID               string          `json:"id"`
	IssueID          string          `json:"issue_id"`
	TaskID           string          `json:"task_id"`
	AgentID          string          `json:"agent_id"`
	TriggerCommentID *string         `json:"trigger_comment_id,omitempty"`
	Status           string          `json:"status"`
	Context          *string         `json:"context,omitempty"`
	Questions        json.RawMessage `json:"questions"`
	Answers          json.RawMessage `json:"answers,omitempty"`
	// M-500: who decided and when, so `question-card show` on an answered
	// card prints the answer's provenance instead of only the questions.
	AnsweredBy     *string `json:"answered_by,omitempty"`
	AnsweredByType *string `json:"answered_by_type,omitempty"`
	AnsweredAt     *string `json:"answered_at,omitempty"`
	// M-709: the timeout policy the asker chose, and — for an open
	// auto_approve card — when the platform will apply its defaults.
	TimeoutAction  string  `json:"timeout_action"`
	TimeoutSeconds *int32  `json:"timeout_seconds,omitempty"`
	AutoApproveAt  *string `json:"auto_approve_at,omitempty"`
	CreatedAt      string  `json:"created_at"`
}

type askPlanStateResponse struct {
	QuestionCards []cardResponse `json:"question_cards"`
	Plan          *planResponse  `json:"plan,omitempty"`
}

func planToResponse(p db.AgentPlan) planResponse {
	return planToResponseWithComments(p, nil)
}

// planToResponseWithComments is the plan page's read: the plan plus its
// commented passages, oldest first.
func planToResponseWithComments(p db.AgentPlan, comments []db.AgentPlanComment) planResponse {
	resp := planResponse{
		ID:       uuidToString(p.ID),
		IssueID:  uuidToString(p.IssueID),
		TaskID:   uuidToString(p.TaskID),
		Title:    p.Title,
		Status:   p.Status,
		Revision: p.Revision,
		Sections: json.RawMessage(p.Sections),
		Comments: make([]planCommentResponse, 0, len(comments)),
	}
	for _, c := range comments {
		resp.Comments = append(resp.Comments, planCommentToResponse(c))
	}
	if p.SubmittedRevision.Valid {
		v := p.SubmittedRevision.Int32
		resp.SubmittedRevision = &v
	}
	if p.ApprovedBy.Valid {
		s := uuidToString(p.ApprovedBy)
		resp.ApprovedBy = &s
	}
	return resp
}

func cardToResponse(c db.AgentQuestionCard) cardResponse {
	resp := cardResponse{
		ID:            uuidToString(c.ID),
		IssueID:       uuidToString(c.IssueID),
		TaskID:        uuidToString(c.TaskID),
		AgentID:       uuidToString(c.AgentID),
		Status:        c.Status,
		Questions:     json.RawMessage(c.Questions),
		TimeoutAction: c.TimeoutAction,
	}
	if resp.TimeoutAction == "" {
		resp.TimeoutAction = "wait"
	}
	if c.CreatedAt.Valid {
		resp.CreatedAt = c.CreatedAt.Time.UTC().Format(time.RFC3339Nano)
	}
	if c.TimeoutSeconds.Valid {
		v := c.TimeoutSeconds.Int32
		resp.TimeoutSeconds = &v
	}
	if c.TriggerCommentID.Valid {
		s := uuidToString(c.TriggerCommentID)
		resp.TriggerCommentID = &s
	}
	if c.Context.Valid {
		resp.Context = &c.Context.String
	}
	if len(c.Answers) > 0 {
		resp.Answers = json.RawMessage(c.Answers)
	}
	if c.AnsweredBy.Valid {
		s := uuidToString(c.AnsweredBy)
		resp.AnsweredBy = &s
	}
	if c.AnsweredByType != "" {
		s := c.AnsweredByType
		resp.AnsweredByType = &s
	}
	if c.AnsweredAt.Valid {
		s := c.AnsweredAt.Time.UTC().Format(time.RFC3339Nano)
		resp.AnsweredAt = &s
	}
	// Only a card-level timeout is a fixed deadline we can display. Without
	// one, the sweeper resolves the deadline every round from project settings
	// and live Owner presence (online 900s/project override, offline floor),
	// so there is no truthful timestamp to render — leave it unset.
	if c.Status == "open" && resp.TimeoutAction == "auto_approve" && c.CreatedAt.Valid && c.TimeoutSeconds.Valid {
		s := c.CreatedAt.Time.Add(time.Duration(c.TimeoutSeconds.Int32) * time.Second).UTC().Format(time.RFC3339Nano)
		resp.AutoApproveAt = &s
	}
	return resp
}

// ---- agent-side handlers ----

// callerRunningIssueTask resolves the task token's task and refuses anything
// that is not the caller's own RUNNING issue task in the URL workspace. An
// agent may only park itself, and only while it is executing.
// taskInPath is false for plan section writes and submits, whose routes carry
// only planId; plan ownership is checked by those handlers after this check.
func (h *Handler) callerRunningIssueTask(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, taskInPath bool) (db.AgentTaskQueue, bool) {
	task, ok := h.taskFromRequestHeader(r)
	if !ok {
		writeError(w, http.StatusForbidden, "ask/plan requires a running task token")
		return db.AgentTaskQueue{}, false
	}
	if taskInPath {
		pathTaskID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "taskId"), "task_id")
		if !ok {
			return db.AgentTaskQueue{}, false
		}
		if task.ID != pathTaskID {
			writeError(w, http.StatusForbidden, "task token does not match the path task")
			return db.AgentTaskQueue{}, false
		}
	}
	if task.Status != "running" {
		writeError(w, http.StatusConflict, "task is not running")
		return db.AgentTaskQueue{}, false
	}
	if !task.IssueID.Valid {
		writeError(w, http.StatusConflict, "ask/plan is available on issue tasks only")
		return db.AgentTaskQueue{}, false
	}
	agent, err := h.Queries.GetAgent(r.Context(), task.AgentID)
	if err != nil || agent.WorkspaceID != workspaceID {
		writeError(w, http.StatusForbidden, "task does not belong to this workspace")
		return db.AgentTaskQueue{}, false
	}
	if !h.requireTaskVisible(w, r, uuidToString(workspaceID), task, http.StatusNotFound, "task not found") {
		return db.AgentTaskQueue{}, false
	}
	return task, true
}

// SubmitAsk handles POST /api/workspaces/{id}/tasks/{taskId}/ask.
// Creates the open card, delivers inbox items to workspace members, parks the
// task, and answers 202 immediately — the tool never waits on the human.
func (h *Handler) SubmitAsk(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	task, ok := h.callerRunningIssueTask(w, r, workspaceID, true)
	if !ok {
		return
	}
	var req askRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := validateAskRequest(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	questionsJSON, err := json.Marshal(req.Questions)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode questions")
		return
	}
	timeoutAction := req.TimeoutAction
	if timeoutAction == "" {
		timeoutAction = "wait"
	}
	var timeoutSeconds *int32
	if req.TimeoutSeconds != nil {
		// An explicit caller deadline stays a card override. Otherwise leave
		// timeout_seconds NULL: the sweeper resolves the deadline each round
		// from the project settings and live Owner presence, so a frozen value
		// here would disable the presence-aware ladder for every real card.
		timeoutSeconds = req.TimeoutSeconds
	}

	card, err := h.TaskService.CreateQuestionCard(r.Context(), task, workspaceID, req.Context, questionsJSON, timeoutAction, timeoutSeconds)
	if err != nil {
		slog.Warn("create question card failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create question card")
		return
	}
	if err := h.deliverAskPlanInbox(r, workspaceID, task.IssueID, "agent_question",
		"The agent asked you a question", "answer it from the issue page", map[string]any{"card_id": uuidToString(card.ID)}); err != nil {
		// Inbox delivery is best-effort: the card itself is the durable ask.
		slog.Warn("ask inbox delivery failed", "error", err)
	}
	if _, err := h.TaskService.BlockTaskForAskPlan(r.Context(), task.ID, service.EvidenceQuestionAnswer, card.ID, service.WaitReasonAskPlan); err != nil {
		if errors.Is(err, service.ErrTaskNotRunning) {
			writeError(w, http.StatusConflict, "task is no longer running")
			return
		}
		slog.Warn("block task for ask failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to park the task")
		return
	}
	writeJSON(w, http.StatusAccepted, askResponse{
		CardID:  uuidToString(card.ID),
		IssueID: uuidToString(task.IssueID),
		Status:  "awaiting_human",
	})
}

// CreatePlan handles POST /api/workspaces/{id}/tasks/{taskId}/plans.
func (h *Handler) CreatePlan(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	task, ok := h.callerRunningIssueTask(w, r, workspaceID, true)
	if !ok {
		return
	}
	var req planCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Title == "" || len(req.Title) > 200 {
		writeError(w, http.StatusBadRequest, "title is required and must be at most 200 characters")
		return
	}
	if len(req.Outline) > planMaxSections {
		writeError(w, http.StatusBadRequest, "outline has too many sections")
		return
	}
	if gateErr := h.refuseUnlessPlanningPhase(r, task); gateErr != nil {
		writeError(w, http.StatusConflict, gateErr.Error())
		return
	}
	if !h.isCurrentIssueAssignee(r, task.IssueID, task.AgentID) {
		writeError(w, http.StatusForbidden, "task agent is not the current issue assignee")
		return
	}
	sections := make([]map[string]any, 0, len(req.Outline))
	for i, heading := range req.Outline {
		sections = append(sections, map[string]any{
			"sectionId": "s" + strconv.Itoa(i+1),
			"heading":   heading,
			"markdown":  "",
		})
	}
	sectionsJSON, err := json.Marshal(sections)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode sections")
		return
	}
	createParams := db.CreateAgentPlanParams{
		ID:          dbid.NewV7(),
		WorkspaceID: workspaceID,
		IssueID:     task.IssueID,
		TaskID:      task.ID,
		AgentID:     task.AgentID,
		Title:       req.Title,
		Sections:    sectionsJSON,
	}
	plan, err := h.Queries.CreateAgentPlan(r.Context(), createParams)
	if err != nil {
		// idx_ap_one_open: another open plan on this issue.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "idx_ap_one_open" {
			openPlan, loadErr := h.Queries.GetOpenAgentPlanByIssue(r.Context(), task.IssueID)
			if loadErr == nil && openPlan.TaskID != task.ID && openPlan.IssueID == task.IssueID &&
				openPlan.WorkspaceID == workspaceID && h.isCurrentIssueAssignee(r, task.IssueID, task.AgentID) {
				// A reassigned issue can be restarted as a new task. Atomically
				// cancel the abandoned open plan, retire its orphaned blocked task,
				// and create the replacement plan.
				createParams.ID = dbid.NewV7()
				superseded, supErr := h.TaskService.SupersedeOpenPlan(r.Context(), openPlan.ID, openPlan.TaskID, createParams)
				if supErr == nil {
					if archErr := inbox.ArchiveResolvedAskPlan(r.Context(), h.Queries, h.Bus,
						uuidToString(workspaceID), uuidToString(task.IssueID),
						[]string{uuidToString(openPlan.TaskID)}); archErr != nil {
						slog.Warn("create plan takeover: archive plan inbox rows failed",
							"plan_id", uuidToString(openPlan.ID), "error", archErr)
					}
					writeJSON(w, http.StatusCreated, planToResponse(superseded))
					return
				}
			}
			writeError(w, http.StatusConflict, "the issue already has an open plan")
			return
		}
		slog.Warn("create plan failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create plan")
		return
	}
	writeJSON(w, http.StatusCreated, planToResponse(plan))
}

// WritePlanSection handles PUT /api/workspaces/{id}/plans/{planId}/sections.
func (h *Handler) WritePlanSection(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	task, ok := h.callerRunningIssueTask(w, r, workspaceID, false)
	if !ok {
		return
	}
	planID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "planId"), "plan_id")
	if !ok {
		return
	}
	var req planWriteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Section.Heading == "" && req.Section.Markdown == "" {
		writeError(w, http.StatusBadRequest, "heading or markdown is required")
		return
	}
	if len(req.Section.Markdown) > planSectionCharMax {
		writeError(w, http.StatusBadRequest, "section body is too large")
		return
	}

	plan, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	if plan.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	// The current issue assignee may take over an earlier plan; unrelated issues
	// and stale assignees remain fenced out.
	if plan.IssueID != task.IssueID {
		writeError(w, http.StatusForbidden, "this plan belongs to another issue")
		return
	}
	if !h.isCurrentIssueAssignee(r, plan.IssueID, task.AgentID) {
		writeError(w, http.StatusForbidden, "this plan belongs to another agent; reassign the issue to the taking-over agent before editing or submitting its plan")
		return
	}
	if isFinalPlanStatus(plan.Status) {
		writeErrorCode(w, http.StatusConflict, "plan_closed", "plan is final and no longer changes")
		return
	}
	if plan.Status != "draft" && plan.Status != "changes_requested" {
		writeErrorCode(w, http.StatusConflict, "plan_not_editable", "plan sections can be written only in draft or changes_requested")
		return
	}

	sectionID := req.Section.SectionID
	if sectionID == "" {
		sectionID = "s" + strconv.Itoa(len(currentPlanSections(plan.Sections))+1)
	}
	merged, mergeErr := mergePlanSection(plan.Sections, sectionID, req.Section.Heading, req.Section.Markdown)
	if mergeErr != nil {
		writeError(w, http.StatusBadRequest, mergeErr.Error())
		return
	}
	updated, err := h.Queries.WriteAgentPlanSection(r.Context(), db.WriteAgentPlanSectionParams{
		ID:           planID,
		Sections:     merged,
		BaseRevision: req.BaseRevision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Stale fence or a state the CAS excludes — report the current values.
		latest, loadErr := h.Queries.GetAgentPlan(r.Context(), planID)
		if loadErr != nil {
			writeError(w, http.StatusConflict, "plan changed; retry with the current revision")
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":            "stale_plan_revision",
			"current_revision": latest.Revision,
			"current_status":   latest.Status,
		})
		return
	}
	if err != nil {
		slog.Warn("write plan section failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to write plan section")
		return
	}
	// M-275: the agent's write lands in the same ledger a human edit uses, so a
	// section's history has no gap. Best-effort: the write itself is committed,
	// and a missing version costs history, not the plan.
	h.recordPlanSectionVersion(r.Context(), updated, sectionID, req.Section.Heading, req.Section.Markdown, "agent", task.AgentID)
	comments, _ := h.Queries.ListAgentPlanComments(r.Context(), planID)
	writeJSON(w, http.StatusOK, planToResponseWithComments(updated, comments))
}

// SubmitPlan handles POST /api/workspaces/{id}/plans/{planId}/submit.
// in_review + inbox 'plan_review' + park the task, one transaction each in
// the same order as ask.
func (h *Handler) SubmitPlan(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	task, ok := h.callerRunningIssueTask(w, r, workspaceID, false)
	if !ok {
		return
	}
	planID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "planId"), "plan_id")
	if !ok {
		return
	}
	var req planSubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	plan, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil || plan.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	if plan.IssueID != task.IssueID {
		writeError(w, http.StatusForbidden, "this plan belongs to another issue")
		return
	}
	if !h.isCurrentIssueAssignee(r, plan.IssueID, task.AgentID) {
		writeError(w, http.StatusForbidden, "this plan belongs to another agent; reassign the issue to the taking-over agent before editing or submitting its plan")
		return
	}
	if isFinalPlanStatus(plan.Status) {
		writeErrorCode(w, http.StatusConflict, "plan_closed", "plan is final and no longer changes")
		return
	}
	if gateErr := h.refuseUnlessPlanningPhase(r, task); gateErr != nil {
		writeError(w, http.StatusConflict, gateErr.Error())
		return
	}
	prevTaskID := plan.TaskID
	submitted, err := h.Queries.SubmitAgentPlan(r.Context(), db.SubmitAgentPlanParams{
		ID:       planID,
		Revision: pgtype.Int4{Int32: req.Revision, Valid: true},
		TaskID:   task.ID,
		AgentID:  task.AgentID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		latest, loadErr := h.Queries.GetAgentPlan(r.Context(), planID)
		if loadErr != nil {
			writeError(w, http.StatusConflict, "plan changed; retry with the current revision")
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":            "stale_plan_revision",
			"current_revision": latest.Revision,
			"current_status":   latest.Status,
		})
		return
	}
	if err != nil {
		slog.Warn("submit plan failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to submit plan")
		return
	}
	if prevTaskID != task.ID {
		if _, retireErr := h.Queries.RetireOrphanedPlanTask(r.Context(), prevTaskID); retireErr != nil && !errors.Is(retireErr, pgx.ErrNoRows) {
			slog.Warn("submit plan takeover: retire prior parked task failed",
				"plan_id", uuidToString(planID), "prev_task_id", uuidToString(prevTaskID), "error", retireErr)
		}
		if archErr := inbox.ArchiveResolvedAskPlan(r.Context(), h.Queries, h.Bus,
			uuidToString(workspaceID), uuidToString(task.IssueID),
			[]string{uuidToString(prevTaskID)}); archErr != nil {
			slog.Warn("submit plan takeover: archive prior plan inbox rows failed",
				"plan_id", uuidToString(planID), "prev_task_id", uuidToString(prevTaskID), "error", archErr)
		}
	}
	issue, err := h.Queries.GetIssue(r.Context(), task.IssueID)
	if err != nil {
		slog.Warn("load issue for plan review inbox failed", "error", err)
	}
	if err := h.deliverAskPlanInbox(r, workspaceID, task.IssueID, "plan_review",
		"The agent submitted a plan for your review", submitted.Title,
		map[string]any{"plan_id": uuidToString(planID), "revision": int(submitted.Revision)}); err != nil {
		slog.Warn("plan inbox delivery failed", "error", err)
	}
	_ = issue
	if _, err := h.TaskService.BlockTaskForAskPlan(r.Context(), task.ID, service.EvidencePlanVerdict, planID, service.WaitReasonAskPlan); err != nil {
		if errors.Is(err, service.ErrTaskNotRunning) {
			writeError(w, http.StatusConflict, "task is no longer running")
			return
		}
		slog.Warn("block task for plan failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to park the task")
		return
	}
	writeJSON(w, http.StatusAccepted, planToResponse(submitted))
}

// isCurrentIssueAssignee verifies the task agent still owns the issue.
func (h *Handler) isCurrentIssueAssignee(r *http.Request, issueID, agentID pgtype.UUID) bool {
	issue, err := h.Queries.GetIssue(r.Context(), issueID)
	return err == nil && issue.AssigneeType.Valid && issue.AssigneeType.String == "agent" &&
		issue.AssigneeID.Valid && issue.AssigneeID == agentID
}

// ---- human-side handlers ----

// AnswerQuestionCard handles POST /api/workspaces/{id}/question-cards/{cardId}/answer.
func (h *Handler) AnswerQuestionCard(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	cardID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "cardId"), "card_id")
	if !ok {
		return
	}
	var req questionAnswerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	card, err := h.Queries.GetAgentQuestionCard(r.Context(), cardID)
	if err != nil || card.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "question card not found")
		return
	}
	if err := validateCardAnswers(card.Questions, req.Answers); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	answersJSON, err := json.Marshal(req.Answers)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode answers")
		return
	}
	answeredBy := parseUUID(requestUserID(r))
	answered, resumeTask, err := h.TaskService.AnswerQuestionCard(r.Context(), cardID, workspaceID, answeredBy, service.AnsweredByMember, answersJSON)
	if errors.Is(err, service.ErrQuestionCardClosed) {
		writeErrorCode(w, http.StatusConflict, "card_closed", "the question card is no longer open")
		return
	}
	if errors.Is(err, service.ErrDuplicatePendingTask) {
		writeErrorCode(w, http.StatusConflict, "run_already_queued", "the answer was recorded but a run is already queued for this issue; the queued run carries the answer")
		return
	}
	if errors.Is(err, service.ErrParkedAgentArchived) {
		writeErrorCode(w, http.StatusConflict, "parked_agent_archived", "the answer was recorded, but the parked agent is archived so a resume run could not be queued")
		return
	}
	if errors.Is(err, service.ErrParkedAgentNoRuntime) {
		writeErrorCode(w, http.StatusConflict, "parked_agent_no_runtime", "the answer was recorded, but the parked agent has no available runtime or tier to resume")
		return
	}
	if err != nil {
		slog.Warn("answer question card failed", "error", err)
		if answered.ID.Valid {
			writeErrorCode(w, http.StatusConflict, "resume_enqueue_failed", "the answer was recorded, but the resume run could not be queued: "+err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to record the answer")
		return
	}
	var resumeTaskID string
	if resumeTask != nil {
		resumeTaskID = uuidToString(resumeTask.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"card":        cardToResponse(answered),
		"resume_task": resumeTaskID,
	})
}

// leadAnswerCard resolves the card and refuses unless the task-token caller is
// the issue project's agent lead in the card's workspace. Shared by the read and
// the answer route so the two can never disagree about who the lead is. The
// bool is false once the response has been written.
func (h *Handler) leadAnswerCard(w http.ResponseWriter, r *http.Request) (db.AgentQuestionCard, db.AgentTaskQueue, bool) {
	cardID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "cardId"), "card_id")
	if !ok {
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "answering on the Owner's behalf requires an agent task token")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	task, ok := h.taskFromRequestHeader(r)
	if !ok || !task.AgentID.Valid {
		writeError(w, http.StatusForbidden, "answering on the Owner's behalf requires an agent task token")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	card, err := h.Queries.GetAgentQuestionCard(r.Context(), cardID)
	if err != nil {
		writeError(w, http.StatusNotFound, "question card not found")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	if h.resolveWorkspaceID(r) != uuidToString(card.WorkspaceID) {
		writeError(w, http.StatusNotFound, "question card not found")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	issue, err := h.Queries.GetIssue(r.Context(), card.IssueID)
	if err != nil {
		writeError(w, http.StatusNotFound, "question card not found")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	if !issue.ProjectID.Valid {
		writeErrorCode(w, http.StatusForbidden, "not_project_lead", "only the project lead may answer on the Owner's behalf")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	project, err := h.Queries.GetProjectInWorkspace(r.Context(), db.GetProjectInWorkspaceParams{
		ID:          issue.ProjectID,
		WorkspaceID: issue.WorkspaceID,
	})
	if err != nil {
		writeErrorCode(w, http.StatusForbidden, "not_project_lead", "only the project lead may answer on the Owner's behalf")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	if !project.LeadType.Valid || project.LeadType.String != "agent" || !project.LeadID.Valid || project.LeadID != task.AgentID {
		writeErrorCode(w, http.StatusForbidden, "not_project_lead", "only the project lead may answer on the Owner's behalf")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	return card, task, true
}

// GetQuestionCardForLead handles GET /api/question-cards/{cardId} (M-332): the
// lead reads the card it was escalated to, so it can see the questions and the
// labels before answering (or see that the Owner already answered it).
//
// M-500: the asking agent itself may also read its own card (to see the
// answer), not just the lead. Anyone else is refused with a message naming who
// may read, not a bare "permission denied".
func (h *Handler) GetQuestionCardForLead(w http.ResponseWriter, r *http.Request) {
	card, _, ok := h.readQuestionCard(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, cardToResponse(card))
}

// readQuestionCard resolves the card for a task-token caller and allows exactly
// two readers: the agent whose task asked (card.AgentID) and the issue's
// project lead agent (the M-332 escalation ladder). Shared by the read route
// only — the lead-answer route keeps its lead-only gate (leadAnswerCard).
func (h *Handler) readQuestionCard(w http.ResponseWriter, r *http.Request) (db.AgentQuestionCard, db.AgentTaskQueue, bool) {
	cardID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "cardId"), "card_id")
	if !ok {
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "reading a question card requires an agent task token; only the asking agent or the issue's project lead may read it")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	task, ok := h.taskFromRequestHeader(r)
	if !ok || !task.AgentID.Valid {
		writeError(w, http.StatusForbidden, "reading a question card requires an agent task token; only the asking agent or the issue's project lead may read it")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	card, err := h.Queries.GetAgentQuestionCard(r.Context(), cardID)
	if err != nil {
		writeError(w, http.StatusNotFound, "question card not found")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	if h.resolveWorkspaceID(r) != uuidToString(card.WorkspaceID) {
		writeError(w, http.StatusNotFound, "question card not found")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	// The asking agent reads its own card, answered or not.
	if task.AgentID == card.AgentID {
		return card, task, true
	}
	issue, err := h.Queries.GetIssue(r.Context(), card.IssueID)
	if err != nil {
		writeError(w, http.StatusNotFound, "question card not found")
		return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
	}
	if issue.ProjectID.Valid {
		if project, err := h.Queries.GetProjectInWorkspace(r.Context(), db.GetProjectInWorkspaceParams{
			ID:          issue.ProjectID,
			WorkspaceID: issue.WorkspaceID,
		}); err == nil && project.LeadType.Valid && project.LeadType.String == "agent" &&
			project.LeadID.Valid && project.LeadID == task.AgentID {
			return card, task, true
		}
	}
	writeError(w, http.StatusForbidden, "only the asking agent or the issue's project lead may read this card")
	return db.AgentQuestionCard{}, db.AgentTaskQueue{}, false
}

// LeadAnswerQuestionCard handles POST /api/question-cards/{cardId}/lead-answer
// (M-332): the project lead answering an escalated ask on the Owner's behalf.
//
// Gates, all of them fail-closed:
//
//   - a task token (X-Actor-Source is server-set by the auth middleware), never
//     a member session — the point is that this is an agent's call recorded as
//     an agent's call;
//   - the caller's agent must BE the issue project's lead (lead_type 'agent',
//     lead_id = the task's agent), in the card's workspace;
//   - the card must have been escalated (escalated_at set) — the ladder has to
//     reach the lead before the lead may stand in for the Owner;
//   - the first-answer-wins CAS in the service is unchanged, so a lead racing
//     the Owner (or a second lead run) still loses with card_closed.
//
// The answer resumes the original parked run exactly as a member's answer does;
// only the stored provenance (answered_by_type='agent') and the run's handoff
// note differ.
func (h *Handler) LeadAnswerQuestionCard(w http.ResponseWriter, r *http.Request) {
	card, task, ok := h.leadAnswerCard(w, r)
	if !ok {
		return
	}
	var req questionAnswerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if !card.EscalatedAt.Valid {
		writeErrorCode(w, http.StatusConflict, "card_not_escalated", "the card has not reached the lead yet; the Owner answers it first")
		return
	}
	if err := validateCardAnswers(card.Questions, req.Answers); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	answersJSON, err := json.Marshal(req.Answers)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode answers")
		return
	}
	answered, resumeTask, err := h.TaskService.AnswerQuestionCard(r.Context(), card.ID, card.WorkspaceID, task.AgentID, service.AnsweredByAgent, answersJSON)
	if errors.Is(err, service.ErrQuestionCardClosed) {
		writeErrorCode(w, http.StatusConflict, "card_closed", "the question card is no longer open")
		return
	}
	if errors.Is(err, service.ErrDuplicatePendingTask) {
		writeErrorCode(w, http.StatusConflict, "run_already_queued", "the answer was recorded but a run is already queued for this issue; the queued run carries the answer")
		return
	}
	if errors.Is(err, service.ErrParkedAgentArchived) {
		writeErrorCode(w, http.StatusConflict, "parked_agent_archived", "the answer was recorded, but the parked agent is archived so a resume run could not be queued")
		return
	}
	if errors.Is(err, service.ErrParkedAgentNoRuntime) {
		writeErrorCode(w, http.StatusConflict, "parked_agent_no_runtime", "the answer was recorded, but the parked agent has no available runtime or tier to resume")
		return
	}
	if err != nil {
		slog.Warn("lead answer question card failed", "error", err)
		if answered.ID.Valid {
			writeErrorCode(w, http.StatusConflict, "resume_enqueue_failed", "the answer was recorded, but the resume run could not be queued: "+err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to record the answer")
		return
	}
	var resumeTaskID string
	if resumeTask != nil {
		resumeTaskID = uuidToString(resumeTask.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"card":        cardToResponse(answered),
		"resume_task": resumeTaskID,
	})
}

// ReviewPlan handles POST /api/workspaces/{id}/plans/{planId}/verdict.
func (h *Handler) ReviewPlan(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	planID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "planId"), "plan_id")
	if !ok {
		return
	}
	var req planVerdictRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Verdict != "approve" && req.Verdict != "changes_requested" && req.Verdict != "cancel" {
		writeError(w, http.StatusBadRequest, "verdict must be approve, changes_requested or cancel")
		return
	}
	if len(req.Comments) > planMaxComments {
		writeError(w, http.StatusBadRequest, "too many comments")
		return
	}
	for _, c := range req.Comments {
		if len(c) > planCommentMax {
			writeError(w, http.StatusBadRequest, "comment is too long")
			return
		}
	}
	if len(req.Note) > planVerdictNoteMax {
		writeError(w, http.StatusBadRequest, "note is too long")
		return
	}
	plan, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil || plan.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	commentsJSON, err := json.Marshal(req.Comments)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode comments")
		return
	}
	reviewedBy := parseUUID(requestUserID(r))
	reviewed, resumeTask, promoted, err := h.TaskService.ReviewPlan(r.Context(), planID, workspaceID, reviewedBy, req.Revision, req.Verdict, commentsJSON, req.Note)
	if promoted != nil {
		// The description write went through the service transaction; publish
		// the same issue:updated shape the UpdateIssue handler publishes so the
		// activity listener records description_updated and clients refresh —
		// even if post-commit resume enqueue fails.
		prefix := ""
		if ws, wsErr := h.Queries.GetWorkspace(r.Context(), workspaceID); wsErr == nil {
			prefix = issuePrefixForWorkspace(ws)
		}
		h.publish(protocol.EventIssueUpdated, uuidToString(workspaceID), "member", requestUserID(r), map[string]any{
			"issue":               issueToResponse(*promoted, prefix),
			"description_changed": true,
		})
	}
	switch {
	case errors.Is(err, service.ErrPlanClosed):
		writeErrorCode(w, http.StatusConflict, "plan_closed", "the plan is final and no longer changes")
		return
	case errors.Is(err, service.ErrPlanNotInReview):
		writeErrorCode(w, http.StatusConflict, "plan_not_in_review", "the plan is not awaiting a verdict")
		return
	case errors.Is(err, service.ErrPlanStaleRevision):
		latest, loadErr := h.Queries.GetAgentPlan(r.Context(), planID)
		body := map[string]any{"error": "stale_plan_revision"}
		if loadErr == nil {
			body["current_revision"] = latest.Revision
			body["current_status"] = latest.Status
			if latest.SubmittedRevision.Valid {
				body["submitted_revision"] = latest.SubmittedRevision.Int32
			}
		}
		writeJSON(w, http.StatusConflict, body)
		return
	case errors.Is(err, service.ErrPlanNeedsComment):
		writeErrorCode(w, http.StatusBadRequest, "review_needs_comment", "changes_requested needs at least one comment or a note")
		return
	case errors.Is(err, service.ErrIssueRevisionConflict):
		writeErrorCode(w, http.StatusConflict, "issue_revision_conflict", "the issue changed while reviewing; retry the verdict")
		return
	case errors.Is(err, service.ErrDuplicatePendingTask):
		writeErrorCode(w, http.StatusConflict, "run_already_queued", "the verdict was recorded but a run is already queued for this issue; the queued run carries the verdict")
		return
	case errors.Is(err, service.ErrParkedAgentArchived):
		writeErrorCode(w, http.StatusConflict, "parked_agent_archived", "the verdict was recorded, but the parked agent is archived so a resume run could not be queued")
		return
	case errors.Is(err, service.ErrParkedAgentNoRuntime):
		writeErrorCode(w, http.StatusConflict, "parked_agent_no_runtime", "the verdict was recorded, but the parked agent has no available runtime or tier to resume")
		return
	case err != nil:
		slog.Warn("review plan failed", "error", err)
		if reviewed.ID.Valid {
			writeErrorCode(w, http.StatusConflict, "resume_enqueue_failed", "the verdict was recorded, but the resume run could not be queued: "+err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to record the verdict")
		return
	}
	var resumeTaskID string
	if resumeTask != nil {
		resumeTaskID = uuidToString(resumeTask.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plan":        planToResponse(reviewed),
		"resume_task": resumeTaskID,
	})
}

// ---- plan review threads (M-275) ----

type planCommentRequest struct {
	BaseRevision    int32   `json:"base_revision"`
	SectionID       string  `json:"section_id"`
	Quote           string  `json:"quote"`
	Body            string  `json:"body"`
	ParentCommentID *string `json:"parent_comment_id"`
}

type planSectionEditRequest struct {
	BaseRevision int32  `json:"base_revision"`
	Heading      string `json:"heading"`
	Markdown     string `json:"markdown"`
}

// CreatePlanComment handles POST /api/workspaces/{id}/plans/{planId}/comments.
//
// Human-only. The base_revision is the page's revision at the moment the human
// selected the passage: a comment that arrives after the plan moved is refused
// with the current revision rather than anchored to text it never saw (the
// same fence every section write and verdict uses).
func (h *Handler) CreatePlanComment(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	planID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "planId"), "plan_id")
	if !ok {
		return
	}
	var req planCommentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" {
		writeError(w, http.StatusBadRequest, "comment text is required")
		return
	}
	if len(body) > planCommentMax {
		writeError(w, http.StatusBadRequest, "comment is too long")
		return
	}
	if len(req.Quote) > planCommentQuoteMax {
		writeError(w, http.StatusBadRequest, "quote is too long")
		return
	}
	plan, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil || plan.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	if isFinalPlanStatus(plan.Status) {
		writeErrorCode(w, http.StatusConflict, "plan_closed", "plan is final and no longer changes")
		return
	}
	if plan.Revision != req.BaseRevision {
		h.writeStalePlanRevision(w, r, planID)
		return
	}
	if req.SectionID != "" {
		if !planHasSection(plan.Sections, req.SectionID) {
			writeError(w, http.StatusBadRequest, "unknown section")
			return
		}
	}
	parent := pgtype.UUID{}
	if req.ParentCommentID != nil && *req.ParentCommentID != "" {
		parsed, parsedOK := parseUUIDOrBadRequest(w, *req.ParentCommentID, "parent_comment_id")
		if !parsedOK {
			return
		}
		parent = parsed
		// A reply must name a comment on THIS plan, or the thread would point
		// outside the plan it renders under.
		parentComment, err := h.Queries.GetAgentPlanComment(r.Context(), parent)
		if err != nil || parentComment.PlanID != planID {
			writeError(w, http.StatusBadRequest, "parent comment not found")
			return
		}
	}
	comment, err := h.Queries.CreateAgentPlanComment(r.Context(), db.CreateAgentPlanCommentParams{
		ID:              dbid.NewV7(),
		WorkspaceID:     workspaceID,
		PlanID:          planID,
		SectionID:       req.SectionID,
		Quote:           req.Quote,
		Body:            body,
		ParentCommentID: parent,
		AuthorUserID:    parseUUID(requestUserID(r)),
		// M-348: the write fence already compared base_revision to the row;
		// persisting it labels the thread with the revision it saw.
		Revision: pgtype.Int4{Int32: req.BaseRevision, Valid: true},
	})
	if err != nil {
		slog.Warn("create plan comment failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to record the comment")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"comment": planCommentToResponse(comment)})
}

// ResolvePlanComment handles
// POST /api/workspaces/{id}/plans/{planId}/comments/{commentId}/resolve.
//
// Human-only and idempotent in the honest direction: a second resolve matches
// no row (the CAS is `resolved_at IS NULL`) and answers 409, so the page knows
// the thread already moved instead of pretending it just resolved it.
func (h *Handler) ResolvePlanComment(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	planID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "planId"), "plan_id")
	if !ok {
		return
	}
	commentID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "commentId"), "comment_id")
	if !ok {
		return
	}
	plan, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil || plan.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	resolved, err := h.Queries.ResolveAgentPlanComment(r.Context(), db.ResolveAgentPlanCommentParams{
		ID:         commentID,
		PlanID:     planID,
		ResolvedBy: parseUUID(requestUserID(r)),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeErrorCode(w, http.StatusConflict, "comment_resolved", "the comment is already resolved")
		return
	}
	if err != nil {
		slog.Warn("resolve plan comment failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to resolve the comment")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"comment": planCommentToResponse(resolved)})
}

// UpdatePlanSection handles
// PUT /api/workspaces/{id}/plans/{planId}/sections/{sectionId}: the human's
// edit of one section.
//
// Fenced on the page's revision. While the plan is in_review the edit also
// advances submitted_revision (M-275 decision 1), so the reviewer's verdict
// rides their own edit instead of 409-ing against a revision their save made.
// The agent's own PUT (no section id in the path) keeps its draft /
// changes_requested restriction: a human owns the review, the agent does not
// edit under it.
func (h *Handler) UpdatePlanSection(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	planID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "planId"), "plan_id")
	if !ok {
		return
	}
	sectionID := chi.URLParam(r, "sectionId")
	if sectionID == "" {
		writeError(w, http.StatusBadRequest, "section_id is required")
		return
	}
	var req planSectionEditRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	heading := strings.TrimSpace(req.Heading)
	if heading == "" {
		writeError(w, http.StatusBadRequest, "heading is required")
		return
	}
	if len(heading) > planSectionHeadingMax {
		writeError(w, http.StatusBadRequest, "heading is too long")
		return
	}
	if len(req.Markdown) > planSectionCharMax {
		writeError(w, http.StatusBadRequest, "section body is too large")
		return
	}
	plan, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil || plan.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	if isFinalPlanStatus(plan.Status) {
		writeErrorCode(w, http.StatusConflict, "plan_closed", "plan is final and no longer changes")
		return
	}
	if plan.Revision != req.BaseRevision {
		h.writeStalePlanRevision(w, r, planID)
		return
	}
	if !planHasSection(plan.Sections, sectionID) {
		writeError(w, http.StatusBadRequest, "unknown section")
		return
	}
	merged, mergeErr := mergePlanSection(plan.Sections, sectionID, heading, req.Markdown)
	if mergeErr != nil {
		writeError(w, http.StatusBadRequest, mergeErr.Error())
		return
	}
	updated, err := h.Queries.UpdateAgentPlanSection(r.Context(), db.UpdateAgentPlanSectionParams{
		ID:           planID,
		Sections:     merged,
		BaseRevision: req.BaseRevision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		h.writeStalePlanRevision(w, r, planID)
		return
	}
	if err != nil {
		slog.Warn("edit plan section failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save the section")
		return
	}
	h.recordPlanSectionVersion(r.Context(), updated, sectionID, heading, req.Markdown, "member", parseUUID(requestUserID(r)))
	comments, _ := h.Queries.ListAgentPlanComments(r.Context(), planID)
	writeJSON(w, http.StatusOK, planToResponseWithComments(updated, comments))
}

// ListPlanSectionHistory handles
// GET /api/workspaces/{id}/plans/{planId}/sections/{sectionId}/history.
//
// The ledger only holds writes made after this migration, so a section that
// predates it has no history: the first read seeds the current text as its one
// version, which is what stops the panel from claiming a section was never
// written.
func (h *Handler) ListPlanSectionHistory(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	planID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "planId"), "plan_id")
	if !ok {
		return
	}
	sectionID := chi.URLParam(r, "sectionId")
	plan, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil || plan.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	versions, err := h.Queries.ListAgentPlanSectionVersions(r.Context(), db.ListAgentPlanSectionVersionsParams{
		PlanID:    planID,
		SectionID: sectionID,
	})
	if err != nil {
		slog.Warn("list plan section versions failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load the section history")
		return
	}
	if len(versions) == 0 {
		if section, found := planSectionByID(plan.Sections, sectionID); found {
			h.recordPlanSectionVersion(r.Context(), plan, sectionID, section.Heading, section.Markdown, "agent", plan.AgentID)
			versions, err = h.Queries.ListAgentPlanSectionVersions(r.Context(), db.ListAgentPlanSectionVersionsParams{
				PlanID:    planID,
				SectionID: sectionID,
			})
			if err != nil {
				slog.Warn("relist plan section versions failed", "error", err)
			}
		}
	}
	items := make([]planSectionVersionResponse, 0, len(versions))
	for _, v := range versions {
		items = append(items, planSectionVersionToResponse(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"section_id": sectionID,
		"revision":   plan.Revision,
		"versions":   items,
	})
}

// planRevisionSection is one section as it read at an older revision. A
// section with no version at or before R predates the ledger: it renders a
// placeholder row (`available: false`) instead of invented text.
type planRevisionSection struct {
	SectionID string `json:"section_id"`
	Heading   string `json:"heading"`
	Markdown  string `json:"markdown"`
	Available bool   `json:"available"`
}

// GetPlanRevision handles
// GET /api/workspaces/{id}/plans/{planId}/revisions/{revision}.
//
// M-348 read-old-revision: the plan's sections as they read at revision R —
// per section the newest ledger version at or before R. 404 for R < 1, for
// R past the current revision, and for a plan in another workspace. Read-only
// member-visible like the rest of the plan read; no RequireHumanActor.
func (h *Handler) GetPlanRevision(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	planID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "planId"), "plan_id")
	if !ok {
		return
	}
	revision64, err := strconv.ParseInt(chi.URLParam(r, "revision"), 10, 32)
	if err != nil || revision64 < 1 {
		writeError(w, http.StatusNotFound, "revision not found")
		return
	}
	revision := int32(revision64)
	plan, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil || plan.WorkspaceID != workspaceID {
		writeError(w, http.StatusNotFound, "plan not found")
		return
	}
	if revision > plan.Revision {
		writeError(w, http.StatusNotFound, "revision not found")
		return
	}
	versions, err := h.Queries.ListAgentPlanSectionVersionsUpto(r.Context(), db.ListAgentPlanSectionVersionsUptoParams{
		PlanID:   planID,
		Revision: revision,
	})
	if err != nil {
		slog.Warn("list plan section versions upto failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load the plan revision")
		return
	}
	bySection := make(map[string]db.AgentPlanSectionVersion, len(versions))
	for _, v := range versions {
		if _, seen := bySection[v.SectionID]; !seen {
			bySection[v.SectionID] = v
		}
	}
	var current []planSectionJSON
	if err := json.Unmarshal(plan.Sections, &current); err != nil {
		slog.Warn("parse plan sections failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load the plan revision")
		return
	}
	seen := make(map[string]bool, len(current)+len(versions))
	sections := make([]planRevisionSection, 0, len(current))
	for _, s := range current {
		seen[s.SectionID] = true
		if v, found := bySection[s.SectionID]; found {
			sections = append(sections, planRevisionSection{
				SectionID: s.SectionID,
				Heading:   v.Heading,
				Markdown:  v.Markdown,
				Available: true,
			})
		} else {
			sections = append(sections, planRevisionSection{
				SectionID: s.SectionID,
				Heading:   s.Heading,
				Markdown:  "",
				Available: false,
			})
		}
	}
	for _, v := range versions {
		if seen[v.SectionID] {
			continue
		}
		seen[v.SectionID] = true
		by := bySection[v.SectionID]
		sections = append(sections, planRevisionSection{
			SectionID: v.SectionID,
			Heading:   by.Heading,
			Markdown:  by.Markdown,
			Available: true,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plan_id":  uuidToString(planID),
		"revision": revision,
		"current":  plan.Revision,
		"status":   plan.Status,
		"sections": sections,
	})
}

// recordPlanSectionVersion appends one accepted section write to the ledger.
// Best-effort by design: the write it records is already committed, and the
// ON CONFLICT in the query makes a replay a no-op.
func (h *Handler) recordPlanSectionVersion(ctx context.Context, plan db.AgentPlan, sectionID, heading, markdown, writerType string, writerID pgtype.UUID) {
	if sectionID == "" {
		return
	}
	if err := h.Queries.CreateAgentPlanSectionVersion(ctx, db.CreateAgentPlanSectionVersionParams{
		ID:          dbid.NewV7(),
		WorkspaceID: plan.WorkspaceID,
		PlanID:      plan.ID,
		SectionID:   sectionID,
		Revision:    plan.Revision,
		Heading:     heading,
		Markdown:    markdown,
		WriterType:  writerType,
		WriterID:    writerID,
	}); err != nil {
		slog.Warn("record plan section version failed", "error", err, "plan_id", uuidToString(plan.ID))
	}
}

// planSectionJSON is a stored section as the agent's tool wrote it (camelCase
// keys inside an otherwise snake_case response).
type planSectionJSON struct {
	SectionID string `json:"sectionId"`
	Heading   string `json:"heading"`
	Markdown  string `json:"markdown"`
}

func planSectionByID(sectionsJSON []byte, sectionID string) (planSectionJSON, bool) {
	var sections []planSectionJSON
	if err := json.Unmarshal(sectionsJSON, &sections); err != nil {
		return planSectionJSON{}, false
	}
	for _, section := range sections {
		if section.SectionID == sectionID {
			return section, true
		}
	}
	return planSectionJSON{}, false
}

func planHasSection(sectionsJSON []byte, sectionID string) bool {
	_, found := planSectionByID(sectionsJSON, sectionID)
	return found
}

// writeStalePlanRevision is the 409 every fenced plan write answers with: the
// current revision and status, so the page re-renders instead of retrying blind.
func (h *Handler) writeStalePlanRevision(w http.ResponseWriter, r *http.Request, planID pgtype.UUID) {
	latest, err := h.Queries.GetAgentPlan(r.Context(), planID)
	if err != nil {
		writeError(w, http.StatusConflict, "plan changed; retry with the current revision")
		return
	}
	body := map[string]any{
		"error":            "stale_plan_revision",
		"current_revision": latest.Revision,
		"current_status":   latest.Status,
	}
	if latest.SubmittedRevision.Valid {
		body["submitted_revision"] = latest.SubmittedRevision.Int32
	}
	writeJSON(w, http.StatusConflict, body)
}

// GetIssueAskPlan handles GET /api/workspaces/{id}/issues/{issueId}/ask-plan:
// the open cards and open plan the island renders (one read for M-120).
func (h *Handler) GetIssueAskPlan(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	issueID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "issueId"), "issue_id")
	if !ok {
		return
	}
	issue, err := h.Queries.GetIssueInWorkspace(r.Context(), db.GetIssueInWorkspaceParams{
		ID:          issueID,
		WorkspaceID: workspaceID,
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "issue not found")
		return
	}
	if !h.requireProjectVisible(w, r, uuidToString(workspaceID), issue.ProjectID, http.StatusNotFound, "issue not found") {
		return
	}
	cards, err := h.Queries.ListOpenQuestionCardsByIssue(r.Context(), issue.ID)
	if err != nil {
		slog.Warn("list open question cards failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load question cards")
		return
	}
	resp := askPlanStateResponse{QuestionCards: make([]cardResponse, 0, len(cards))}
	for _, c := range cards {
		resp.QuestionCards = append(resp.QuestionCards, cardToResponse(c))
	}
	plan, err := h.Queries.GetOpenAgentPlanByIssue(r.Context(), issue.ID)
	if err == nil {
		comments, commentsErr := h.Queries.ListAgentPlanComments(r.Context(), plan.ID)
		if commentsErr != nil {
			slog.Warn("load plan comments failed", "error", commentsErr)
		}
		p := planToResponseWithComments(plan, comments)
		resp.Plan = &p
	} else if !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("load open plan failed", "error", err)
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---- daemon park report ----

// TaskBlockedRequest is the daemon's park report body.
type TaskBlockedRequest struct {
	SessionID     string            `json:"session_id,omitempty"`
	WorkDir       string            `json:"work_dir,omitempty"`
	Provider      string            `json:"provider,omitempty"`
	ContextCursor map[string]string `json:"context_cursor,omitempty"`
}

// BlockTask handles POST /api/daemon/tasks/{taskId}/blocked: the daemon
// observed the blocked status on its cancel poll, interrupted the local agent,
// and reports the session so the answer's resume run can continue it.
func (h *Handler) BlockTask(w http.ResponseWriter, r *http.Request) {
	task, workspaceID, ok := h.requireDaemonTaskAccessWithWorkspace(w, r, chi.URLParam(r, "taskId"))
	if !ok {
		return
	}
	var req TaskBlockedRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	recorded, err := h.TaskService.RecordBlockedTaskSession(r.Context(), task.ID, req.SessionID, req.WorkDir)
	if err != nil {
		slog.Warn("record blocked task session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to record parked session")
		return
	}
	// M-830: commit the turn-prompt cursor on a parked checkpoint too, so an
	// answer run can resume in delta mode. Best-effort.
	if req.SessionID != "" && len(req.ContextCursor) > 0 {
		provider := req.Provider
		if provider == "" {
			provider = h.taskRuntimeProvider(r.Context(), task.RuntimeID)
		}
		if provider == "" {
			provider = "dsh"
		}
		for part, hash := range req.ContextCursor {
			if err := h.Queries.UpsertSessionContextCursor(r.Context(), db.UpsertSessionContextCursorParams{
				WorkspaceID: parseUUID(workspaceID),
				Provider:    provider,
				SessionID:   req.SessionID,
				Part:        part,
				Hash:        hash,
				ComposedAt:  pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
			}); err != nil {
				slog.Warn("block task: failed to upsert session context cursor", "task_id", chi.URLParam(r, "taskId"), "part", part, "error", err)
			}
		}
	}
	if recorded == nil {
		// Not blocked anymore — advisory no-op, same contract as a late ack.
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---- shared helpers ----

func (h *Handler) workspaceIDFromURL(w http.ResponseWriter, r *http.Request) (pgtype.UUID, bool) {
	return parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
}

func validateAskRequest(req askRequest) error {
	if req.TimeoutAction != "" && req.TimeoutAction != "wait" && req.TimeoutAction != "auto_approve" {
		return errors.New("timeout_action must be \"wait\" or \"auto_approve\"")
	}
	if req.TimeoutSeconds != nil && (*req.TimeoutSeconds < askTimeoutMinSeconds || *req.TimeoutSeconds > askTimeoutMaxSeconds) {
		return errors.New("timeout_seconds must be " + strconv.Itoa(askTimeoutMinSeconds) + " to " + strconv.Itoa(askTimeoutMaxSeconds))
	}
	if len(req.Context) > askContextLimit {
		return errors.New("context is too long (max " + strconv.Itoa(askContextLimit) + ")")
	}
	if len(req.Questions) == 0 || len(req.Questions) > askMaxQuestions {
		return errors.New("questions must be 1 to " + strconv.Itoa(askMaxQuestions))
	}
	for i, q := range req.Questions {
		if q.Prompt == "" || len(q.Prompt) > askPromptLimit {
			return errors.New("question " + strconv.Itoa(i+1) + " prompt must be 1 to " + strconv.Itoa(askPromptLimit) + " characters")
		}
		if len(q.Options) < askMinOptions || len(q.Options) > askMaxOptions {
			return errors.New("question " + strconv.Itoa(i+1) + " must have " + strconv.Itoa(askMinOptions) + " to " + strconv.Itoa(askMaxOptions) + " options")
		}
		for _, o := range q.Options {
			if o.Label == "" || len(o.Label) > askLabelLimit {
				return errors.New("option labels must be 1 to " + strconv.Itoa(askLabelLimit) + " characters")
			}
			if len(o.Description) > askDescriptionLimit {
				return errors.New("option descriptions must be at most " + strconv.Itoa(askDescriptionLimit) + " characters")
			}
		}
		defaults := 0
		for _, o := range q.Options {
			if o.Default {
				defaults++
			}
		}
		if !q.Multiple && defaults > 1 {
			return errors.New("question " + strconv.Itoa(i+1) + " marks more than one default option")
		}
		if req.TimeoutAction == "auto_approve" && defaults == 0 {
			return errors.New("question " + strconv.Itoa(i+1) + " needs a default:true option when timeout_action is auto_approve")
		}
	}
	return nil
}

// validateCardAnswers enforces one answer per question in order, with the
// selected indexes inside the option range (team-room normalizeDecisionAnswers).
func validateCardAnswers(questionsJSON []byte, answers []planAnswerItem) error {
	var questions []cardQuestion
	if err := json.Unmarshal(questionsJSON, &questions); err != nil {
		return errors.New("card questions are unreadable")
	}
	if len(answers) != len(questions) {
		return errors.New("one answer per question is required, in question order")
	}
	for i, a := range answers {
		q := questions[i]
		if len(a.Selected) == 0 && a.Text == "" {
			return errors.New("question " + strconv.Itoa(i+1) + " needs a selected option or an answer text")
		}
		if !q.Multiple && len(a.Selected) > 1 {
			return errors.New("question " + strconv.Itoa(i+1) + " allows only one selection")
		}
		for _, idx := range a.Selected {
			if idx < 0 || idx >= len(q.Options) {
				return errors.New("question " + strconv.Itoa(i+1) + " has an out-of-range option index")
			}
		}
		if len(a.Text) > askAnswerTextLimit {
			return errors.New("answer text for question " + strconv.Itoa(i+1) + " is too long")
		}
	}
	return nil
}

// refuseUnlessPlanningPhase enforces the plan gate: the issue must still be
// backlog/todo/planing_2 and no OTHER task may be active for it (the caller
// is excluded — it is running by construction). blocked is not active.
func (h *Handler) refuseUnlessPlanningPhase(r *http.Request, task db.AgentTaskQueue) error {
	issue, err := h.Queries.GetIssue(r.Context(), task.IssueID)
	if err != nil {
		return errors.New("failed to load issue")
	}
	if !isPlanningStatus(issue.Status) {
		return errors.New("a plan is proposed only while the issue is backlog, todo or planing_2")
	}
	active, err := h.Queries.CountActiveTasksForIssueExcluding(r.Context(), db.CountActiveTasksForIssueExcludingParams{
		IssueID:        issue.ID,
		ExcludedTaskID: task.ID,
	})
	if err != nil {
		return errors.New("failed to check active tasks")
	}
	if active > 0 {
		return errors.New("the issue has another active task; wait for it to finish before proposing a plan")
	}
	return nil
}

func isPlanningStatus(status string) bool {
	switch status {
	case "backlog", "todo", "planing_2":
		return true
	default:
		return false
	}
}

func isFinalPlanStatus(status string) bool {
	return status == "approved" || status == "cancelled"
}

func currentPlanSections(sectionsJSON []byte) []map[string]any {
	var sections []map[string]any
	_ = json.Unmarshal(sectionsJSON, &sections)
	return sections
}

func mergePlanSection(sectionsJSON []byte, sectionID, heading, markdown string) ([]byte, error) {
	var sections []map[string]any
	if err := json.Unmarshal(sectionsJSON, &sections); err != nil {
		sections = nil
	}
	merged := map[string]any{"sectionId": sectionID, "heading": heading, "markdown": markdown}
	for i, s := range sections {
		if id, _ := s["sectionId"].(string); id == sectionID {
			sections[i] = merged
			return json.Marshal(sections)
		}
	}
	sections = append(sections, merged)
	return json.Marshal(sections)
}

// deliverAskPlanInbox inserts one inbox item per workspace member.
// CreateIfEligible quietly skips recipients who are not workspace members.
func (h *Handler) deliverAskPlanInbox(r *http.Request, workspaceID, issueID pgtype.UUID, notifType, title, preview string, details map[string]any) error {
	members, err := h.Queries.ListMembers(r.Context(), workspaceID)
	if err != nil {
		return err
	}
	detailsJSON, err := json.Marshal(details)
	if err != nil {
		return err
	}
	body := pgtype.Text{String: preview, Valid: preview != ""}
	for _, m := range members {
		item, inserted, err := inbox.CreateIfEligible(r.Context(), h.Queries, db.CreateInboxItemParams{
			ID:            dbid.NewV7(),
			WorkspaceID:   workspaceID,
			RecipientType: "member",
			RecipientID:   m.UserID,
			Type:          notifType,
			Severity:      "action_required",
			IssueID:       issueID,
			Title:         title,
			Body:          body,
			ActorType:     pgtype.Text{String: "agent", Valid: true},
			ActorID:       pgtype.UUID{},
			Details:       detailsJSON,
		})
		if err != nil {
			return err
		}
		if inserted {
			h.publish(protocol.EventInboxNew, uuidToString(workspaceID), "system", "", map[string]any{
				"item": inboxToResponse(item),
				"user": uuidToString(m.UserID),
			})
		}
	}
	return nil
}

// GetOwnerReturnDigest handles GET /api/workspaces/{id}/owner-return-digest.
// Returns the pending wait cards, open plans, and recent auto-default-answered
// cards that back an owner_return_digest inbox item, so the UI can render
// confirm/reopen actions.
func (h *Handler) GetOwnerReturnDigest(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	member, ok := h.requireWorkspaceMember(w, r, util.UUIDToString(workspaceID), "workspace not found")
	if !ok {
		return
	}
	if member.Role != "owner" {
		writeError(w, http.StatusForbidden, "only workspace owners can view the return digest")
		return
	}
	waitCards, err := h.Queries.ListPendingWaitQuestionCardsByWorkspace(r.Context(), workspaceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list wait cards")
		return
	}
	openPlans, err := h.Queries.ListOpenPlansByWorkspace(r.Context(), workspaceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list open plans")
		return
	}
	since := time.Now().Add(-7 * 24 * time.Hour)
	autoCards, err := h.Queries.ListAutoDefaultAnsweredCardsSince(r.Context(), db.ListAutoDefaultAnsweredCardsSinceParams{
		WorkspaceID: workspaceID,
		AnsweredAt:  pgtype.Timestamptz{Time: since, Valid: true},
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list auto-default cards")
		return
	}
	// Use the same response converters as the ask-plan panel: raw db rows
	// carry []byte questions/answers/sections, which encoding/json would emit
	// as base64 strings instead of the JSON arrays the digest UI reads.
	waitResponses := make([]cardResponse, 0, len(waitCards))
	for _, c := range waitCards {
		waitResponses = append(waitResponses, cardToResponse(c))
	}
	planResponses := make([]planResponse, 0, len(openPlans))
	for _, p := range openPlans {
		planResponses = append(planResponses, planToResponse(p))
	}
	autoResponses := make([]cardResponse, 0, len(autoCards))
	for _, c := range autoCards {
		autoResponses = append(autoResponses, cardToResponse(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"wait_cards":         waitResponses,
		"open_plans":         planResponses,
		"auto_default_cards": autoResponses,
	})
}

// confirmedAskDecision renders the questions and the auto-approved answers
// into the human decision record. A bare card UUID is not a decision a later
// reader can act on.
func confirmedAskDecision(card db.AgentQuestionCard) (string, string) {
	var questions []cardQuestion
	var answers []planAnswerItem
	_ = json.Unmarshal(card.Questions, &questions)
	_ = json.Unmarshal(card.Answers, &answers)
	problems := make([]string, 0, len(questions))
	decisions := make([]string, 0, len(questions))
	for i, q := range questions {
		problems = append(problems, "Q"+strconv.Itoa(i+1)+": "+q.Prompt)
		chosen := []string{}
		if i < len(answers) {
			for _, idx := range answers[i].Selected {
				if idx >= 0 && idx < len(q.Options) {
					chosen = append(chosen, q.Options[idx].Label)
				}
			}
			if len(chosen) == 0 && strings.TrimSpace(answers[i].Text) != "" {
				chosen = append(chosen, answers[i].Text)
			}
		}
		if len(chosen) == 0 {
			chosen = []string{"(no option selected)"}
		}
		decisions = append(decisions, "A"+strconv.Itoa(i+1)+": "+strings.Join(chosen, ", "))
	}
	if len(problems) == 0 {
		problems = append(problems, "question card "+util.UUIDToString(card.ID))
	}
	if len(decisions) == 0 {
		decisions = append(decisions, "auto-approved defaults")
	}
	return strings.Join(problems, " | "), strings.Join(decisions, " | ")
}

// ConfirmAutoDefaultQuestionCard handles
// POST /api/workspaces/{id}/question-cards/{cardId}/confirm-auto-default.
func (h *Handler) ConfirmAutoDefaultQuestionCard(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	// Route middleware (router.go) enforces workspace membership and
	// RequireHumanActor; the role gate below is the handler's own because
	// the member-level route group does not check owner/admin. A machine
	// credential (task token) must never confirm its own card either.
	member, ok := h.requireWorkspaceMember(w, r, util.UUIDToString(workspaceID), "workspace not found")
	if !ok {
		return
	}
	if member.Role != "owner" {
		writeError(w, http.StatusForbidden, "only workspace owners can confirm auto-default answers")
		return
	}
	if isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	cardID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "cardId"), "card_id")
	if !ok {
		return
	}
	// Scoped lookup: a card outside this workspace is 404, so no other
	// workspace's card state is observable through this route.
	card, err := h.Queries.GetAgentQuestionCardInWorkspace(r.Context(), db.GetAgentQuestionCardInWorkspaceParams{
		ID:          cardID,
		WorkspaceID: workspaceID,
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "question card not found")
		return
	}
	if card.Status != "answered" || card.AnsweredByType != "auto_default" {
		// A non-CAS state means the card was confirmed or reopened through
		// another route since the digest rendered it — report that, not 404.
		writeError(w, http.StatusConflict, "card is not an auto-default answer")
		return
	}
	issue, err := h.Queries.GetIssue(r.Context(), card.IssueID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load issue")
		return
	}
	userID := parseUUID(requestUserID(r))
	problem, decided := confirmedAskDecision(card)
	commentID := dbid.NewV7()
	content := "Confirmed the auto-approved default answer: " + decided + "."
	// CAS, comment and decision record commit together. A partial write would
	// leave an answered card with no human decision on record and no way to
	// retry, because the CAS refuses every later confirmation.
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start confirmation")
		return
	}
	defer tx.Rollback(r.Context())
	qtx := h.Queries.WithTx(tx)
	updated, err := qtx.ConfirmAutoDefaultQuestionCard(r.Context(), db.ConfirmAutoDefaultQuestionCardParams{
		ID:         cardID,
		AnsweredBy: userID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusConflict, "card is not an auto-default answer")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to confirm card")
		return
	}
	if _, err := qtx.CreateComment(r.Context(), db.CreateCommentParams{
		ID:          commentID,
		IssueID:     card.IssueID,
		WorkspaceID: card.WorkspaceID,
		AuthorType:  "system",
		AuthorID:    pgtype.UUID{Valid: true},
		Content:     content,
		Type:        "system",
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to record confirmation comment")
		return
	}
	if err := qtx.CreateIssueDecisionRecord(r.Context(), db.CreateIssueDecisionRecordParams{
		ID:          dbid.NewV7(),
		WorkspaceID: card.WorkspaceID,
		IssueID:     card.IssueID,
		CommentID:   commentID,
		Problem:     problem,
		Decided:     decided,
		SourceKind:  "ask_answer",
		ActorID:     userID,
		Scope:       "issue",
		ProjectID:   issue.ProjectID,
		OwnerQuote:  content,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to record decision")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to commit confirmation")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"card": cardToResponse(updated)})
}

// ReopenAutoDefaultQuestionCard handles
// POST /api/workspaces/{id}/question-cards/{cardId}/reopen.
func (h *Handler) ReopenAutoDefaultQuestionCard(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	// Route middleware (router.go) enforces workspace membership and
	// RequireHumanActor; the owner-only gate below is the handler's own
	// because the member-level route group does not check roles.
	member, ok := h.requireWorkspaceMember(w, r, util.UUIDToString(workspaceID), "workspace not found")
	if !ok {
		return
	}
	if member.Role != "owner" {
		writeError(w, http.StatusForbidden, "only workspace owners can reopen auto-default answers")
		return
	}
	if isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	cardID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "cardId"), "card_id")
	if !ok {
		return
	}
	card, err := h.Queries.GetAgentQuestionCardInWorkspace(r.Context(), db.GetAgentQuestionCardInWorkspaceParams{
		ID:          cardID,
		WorkspaceID: workspaceID,
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "question card not found")
		return
	}
	if card.Status != "answered" || card.AnsweredByType != "auto_default" {
		// A non-CAS state means the card was confirmed or reopened through
		// another route since the digest rendered it — report that, not 404.
		writeError(w, http.StatusConflict, "card is not an auto-default answer")
		return
	}
	// CAS, comment commit together: a reopened card always carries the
	// system note that the decision is no longer binding, and a failed
	// reopen leaves no orphan comment behind.
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start reopen")
		return
	}
	defer tx.Rollback(r.Context())
	qtx := h.Queries.WithTx(tx)
	updated, err := qtx.ReopenAutoDefaultQuestionCard(r.Context(), cardID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusConflict, "card is not an auto-default answer")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to reopen card")
		return
	}
	// The system comment names the action, not the actor: the card row keeps
	// no person reference, and the comment stays valid for whoever reads it.
	content := "The auto-default answer on question card " + util.UUIDToString(card.ID) +
		" was reopened; the decision is no longer binding."
	if _, err := qtx.CreateComment(r.Context(), db.CreateCommentParams{
		ID:          dbid.NewV7(),
		IssueID:     card.IssueID,
		WorkspaceID: card.WorkspaceID,
		AuthorType:  "system",
		AuthorID:    pgtype.UUID{Valid: true},
		Content:     content,
		Type:        "system",
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to record reopen comment")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to commit reopen")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"card": cardToResponse(updated)})
}
