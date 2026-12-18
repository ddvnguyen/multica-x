package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/storage"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// MMXInsightsWorkspaceIDEnv / MMXInsightsProjectIDEnv configure where a
// submitted report is filed as a labeled issue. Unset (either one) means
// pure upstream behavior: the report is stored, no card is filed.
const (
	MMXInsightsWorkspaceIDEnv = "MMX_INSIGHTS_WORKSPACE_ID"
	MMXInsightsProjectIDEnv   = "MMX_INSIGHTS_PROJECT_ID"
)

// maybeCreateInsightsIssue files the report as a labeled issue in the
// Insights workspace/project configured by env vars. Failures are logged,
// never surfaced: the report itself is already stored.
//
// This is the MMX fork hook for handler/feedback.go. Everything the upstream
// handler needs (POST /api/feedback, the hourly rate limit, the feedback row,
// the response shape) stays in feedback.go; filing a card is the only fork
// behavior and lives here.
func (h *Handler) maybeCreateInsightsIssue(r *http.Request, fb db.Feedback, userID, message, reportType, severity string, host *FeedbackHostContext, url string, clientLogs *FeedbackClientLogs, png []byte) feedbackTriageOutcome {
	if h.IssueService == nil {
		return feedbackTriageOutcome{Status: feedbackTriageUnconfigured}
	}
	if reportType == "" {
		// Legacy Help-menu feedback (no type) stays card-less, matching the
		// old triage gating: only report-issue reports file a card.
		return feedbackTriageOutcome{Status: feedbackTriageUnconfigured}
	}
	wsStr := strings.TrimSpace(os.Getenv(MMXInsightsWorkspaceIDEnv))
	projStr := strings.TrimSpace(os.Getenv(MMXInsightsProjectIDEnv))
	if wsStr == "" || projStr == "" {
		return feedbackTriageOutcome{Status: feedbackTriageUnconfigured}
	}
	wsUUID, err := util.ParseUUID(wsStr)
	if err != nil {
		if h.Metrics != nil {
			h.Metrics.RecordFeedbackTriageFailed("create_failed")
		}
		return feedbackTriageOutcome{Status: feedbackTriageFailed}
	}
	projUUID, err := util.ParseUUID(projStr)
	if err != nil {
		if h.Metrics != nil {
			h.Metrics.RecordFeedbackTriageFailed("create_failed")
		}
		return feedbackTriageOutcome{Status: feedbackTriageFailed}
	}
	targetWS := wsUUID
	projectUUID := projUUID

	// Validate project belongs to target workspace.
	proj, err := h.Queries.GetProjectInWorkspace(r.Context(), db.GetProjectInWorkspaceParams{ID: projectUUID, WorkspaceID: targetWS})
	if err != nil {
		slog.Warn("insights project lookup failed", "error", err)
		if h.Metrics != nil {
			h.Metrics.RecordFeedbackTriageFailed("create_failed")
		}
		return feedbackTriageOutcome{Status: feedbackTriageFailed}
	}

	// Resolve type/severity labels (find or create). Machine-readable names
	// are what mmx-scan / mmx-retro query for M-855 problem intake.
	labelIDs := h.resolveInsightsLabels(r.Context(), targetWS, reportType, severity)

	// Assign to the target project's lead when one is configured, so triage
	// lands in someone's queue (mirrors the previous triage behavior).
	var assigneeID pgtype.UUID
	var assigneeType pgtype.Text
	if proj.LeadID.Valid {
		assigneeID = proj.LeadID
		if proj.LeadType.Valid && strings.TrimSpace(proj.LeadType.String) != "" {
			assigneeType = pgtype.Text{String: strings.TrimSpace(proj.LeadType.String), Valid: true}
		} else {
			assigneeType = pgtype.Text{String: "member", Valid: true}
		}
	}

	title := feedbackTriageTitle(message)
	description := FeedbackTriageDescription(fb, message, reportType, severity)

	params := service.IssueCreateParams{
		WorkspaceID:  targetWS,
		Title:        title,
		Description:  pgtype.Text{String: description, Valid: true},
		Status:       h.feedbackTriageStatus(r.Context(), targetWS, projectUUID),
		Priority:     "none",
		CreatorType:  "member",
		CreatorID:    parseUUID(userID),
		ProjectID:    projectUUID,
		LabelIDs:     labelIDs,
		AssigneeID:   assigneeID,
		AssigneeType: assigneeType,
	}
	res, err := h.IssueService.Create(r.Context(), params, service.IssueCreateOpts{})
	if err != nil {
		slog.Warn("create insights issue failed", "error", err)
		if h.Metrics != nil {
			h.Metrics.RecordFeedbackTriageFailed("create_failed")
		}
		return feedbackTriageOutcome{Status: feedbackTriageFailed}
	}
	if _, err := h.Queries.LinkFeedbackIssue(r.Context(), db.LinkFeedbackIssueParams{
		ID:      fb.ID,
		IssueID: res.Issue.ID,
	}); err != nil {
		slog.Warn("link feedback to insights issue failed", "error", err)
		if h.Metrics != nil {
			h.Metrics.RecordFeedbackTriageFailed("create_failed")
		}
	}

	// Screenshot and full client logs are durable issue attachments, not
	// expiring feedback objects — the old 60d/3d screenshot sweeper is gone.
	AttachInsightsFiles(r.Context(), h.Storage, h.Queries, targetWS, res.Issue.ID, userID, png, clientLogs)

	outcome := feedbackTriageOutcome{Status: feedbackTriageFiled}
	// The card lives in the Insights workspace; a link built in the reporter's
	// workspace would be dead. Only expose the identifiers when they share a
	// workspace.
	if !fb.WorkspaceID.Valid || fb.WorkspaceID == targetWS {
		outcome.IssueID = uuidToString(res.Issue.ID)
		outcome.IssueIdentifier = service.IssueIdentifier(h.getIssuePrefix(r.Context(), res.Issue.WorkspaceID), res.Issue.Number)
	}
	return outcome
}

// attachInsightsFiles copies the report's screenshot and full client-log
// buffer into issue attachments. Each copy is best-effort: a report already
// filed must never fail because a secondary object upload failed.
func AttachInsightsFiles(ctx context.Context, storage storage.Storage, queries *db.Queries, workspaceID, issueID pgtype.UUID, uploaderID string, png []byte, clientLogs *FeedbackClientLogs) {
	if storage == nil {
		return
	}
	// Dedupe per filename: never add a file that is already attached to the
	// issue, so reruns (backfill pass 2, retries) do not duplicate rows.
	existing := map[string]bool{}
	if queries != nil {
		if atts, err := queries.ListAttachmentsByIssue(ctx, db.ListAttachmentsByIssueParams{IssueID: issueID, WorkspaceID: workspaceID}); err == nil {
			for _, a := range atts {
				existing[a.Filename] = true
			}
		}
	}
	type reportFile struct {
		name        string
		contentType string
		data        []byte
	}
	files := make([]reportFile, 0, 2)
	if len(png) > 0 && !existing["screenshot.png"] {
		files = append(files, reportFile{name: "screenshot.png", contentType: "image/png", data: png})
	}
	if clientLogs != nil && (len(clientLogs.Errors) > 0 || len(clientLogs.API) > 0) && !existing["client-logs.json"] {
		if data, err := json.MarshalIndent(clientLogs, "", "  "); err == nil {
			files = append(files, reportFile{name: "client-logs.json", contentType: "application/json", data: data})
		}
	}
	for _, f := range files {
		id, err := uuid.NewV7()
		if err != nil {
			slog.Warn("insights attachment id failed", "error", err)
			continue
		}
		key := "workspaces/" + uuidToString(workspaceID) + "/" + id.String() + path.Ext(f.name)
		url, err := storage.Upload(ctx, key, f.data, f.contentType, f.name)
		if err != nil {
			slog.Warn("insights attachment upload failed", "error", err)
			continue
		}
		_, err = queries.CreateAttachment(ctx, db.CreateAttachmentParams{
			ID:           pgtype.UUID{Bytes: id, Valid: true},
			WorkspaceID:  workspaceID,
			UploaderType: "member",
			UploaderID:   parseUUID(uploaderID),
			Filename:     f.name,
			ContentType:  f.contentType,
			SizeBytes:    int64(len(f.data)),
			Url:          url,
			IssueID:      issueID,
		})
		if err != nil {
			slog.Warn("insights attachment record failed", "error", err)
			storage.Delete(ctx, storage.KeyFromURL(url))
		}
	}
}

func (h *Handler) resolveInsightsLabels(ctx context.Context, ws pgtype.UUID, reportType, severity string) []pgtype.UUID {
	var out []pgtype.UUID
	names := []string{}
	if reportType != "" {
		names = append(names, reportType)
	}
	if severity != "" {
		names = append(names, severity)
	}
	if len(names) == 0 {
		return out
	}
	labels, err := h.Queries.ListLabels(ctx, db.ListLabelsParams{WorkspaceID: ws, ResourceType: "issue"})
	if err != nil {
		return out
	}
	byName := map[string]pgtype.UUID{}
	for _, l := range labels {
		byName[strings.ToLower(l.Name)] = l.ID
	}
	for _, name := range names {
		key := strings.ToLower(name)
		if id, ok := byName[key]; ok {
			out = append(out, id)
			continue
		}
		created, err := h.Queries.CreateLabel(ctx, db.CreateLabelParams{
			WorkspaceID:  ws,
			ResourceType: "issue",
			Name:         name,
			Description:  "Report " + name,
			Color:        "#808080",
		})
		if err == nil {
			out = append(out, created.ID)
			byName[key] = created.ID
		}
	}
	return out
}

// feedbackTriageStatus returns "triage" when the Feedback project's workflow
// lists it, else "todo".
func (h *Handler) feedbackTriageStatus(ctx context.Context, workspaceID, projectID pgtype.UUID) string {
	def, _, err := issueworkflow.ForProject(ctx, h.Queries, workspaceID, projectID)
	if err != nil || def == nil {
		return "todo"
	}
	if def.Has("triage") {
		return "triage"
	}
	return "todo"
}
