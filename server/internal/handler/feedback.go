package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/logger"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// feedbackImageRegex is a coarse check for markdown image syntax ![alt](url).
var feedbackImageRegex = regexp.MustCompile(`!\[[^\]]*\]\([^)]+\)`)

const (
	feedbackMaxMessageLen                = 10000
	feedbackHourlyRateLimit              = 10
	desktopRouteErrorFeedbackContextKind = "desktop_route_error"
	feedbackBodyLimit                    = 64 * 1024
)

type FeedbackErrorContext struct {
	Name    string `json:"name"`
	Message string `json:"message"`
	Stack   string `json:"stack,omitempty"`
}

type FeedbackContext struct {
	Kind    string               `json:"kind"`
	Trigger string               `json:"trigger"`
	Error   FeedbackErrorContext `json:"error"`
}

type CreateFeedbackRequest struct {
	Message     string           `json:"message"`
	URL         string           `json:"url"`
	Kind        string           `json:"kind"`
	WorkspaceID *string          `json:"workspace_id,omitempty"`
	Context     *FeedbackContext `json:"context,omitempty"`
	Type       *string             `json:"type,omitempty"`
	Severity   *string             `json:"severity,omitempty"`
	Host       *FeedbackHostContext `json:"host,omitempty"`
	ClientLogs *FeedbackClientLogs  `json:"client_logs,omitempty"`
}

type FeedbackResponse struct {
	ID              string  `json:"id"`
	CreatedAt       string  `json:"created_at"`
	IssueID         *string `json:"issue_id,omitempty"`
	IssueIdentifier *string `json:"issue_identifier,omitempty"`
	TriageStatus    string  `json:"triage_status,omitempty"`
}

func (h *Handler) CreateFeedback(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var req CreateFeedbackRequest
	var png []byte
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		parsedReq, parsedPNG, ok := h.parseFeedbackMultipart(w, r)
		if !ok {
			return
		}
		req = parsedReq
		png = parsedPNG
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, feedbackBodyLimit)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}

	message := strings.TrimSpace(req.Message)
	if message == "" {
		writeError(w, http.StatusBadRequest, "message is required")
		return
	}
	if len(message) > feedbackMaxMessageLen {
		writeError(w, http.StatusBadRequest, "message too long")
		return
	}
	if !validFeedbackContext(req.Context) {
		writeError(w, http.StatusBadRequest, "invalid feedback context")
		return
	}

	reportType, severity, host, ok := h.normalizeFeedbackForkFields(w, req)
	if !ok {
		return
	}

	count, err := h.Queries.CountRecentFeedbackByUser(r.Context(), parseUUID(userID))
	if err != nil {
		slog.Warn("count recent feedback failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to check rate limit")
		return
	}
	if count >= feedbackHourlyRateLimit {
		writeError(w, http.StatusTooManyRequests, "too many feedback submissions, please try again later")
		return
	}

	platform, version, clientOS := middleware.ClientMetadataFromContext(r.Context())
	metadata := map[string]any{
		"url":        req.URL,
		"platform":   platform,
		"version":    version,
		"os":         clientOS,
		"user_agent": r.UserAgent(),
	}
	if req.Context != nil {
		metadata["context"] = req.Context
	}
	h.augmentFeedbackMetadata(metadata, req, host)

	metaBytes, err := json.Marshal(metadata)
	if err != nil {
		metaBytes = []byte("{}")
	}

	var workspaceID pgtype.UUID
	if req.WorkspaceID != nil && *req.WorkspaceID != "" {
		ws, ok := parseUUIDOrBadRequest(w, *req.WorkspaceID, "workspace_id")
		if !ok {
			return
		}
		workspaceID = ws
	}

	var fb db.Feedback
	if len(png) > 0 {
		fb, err = h.insertFeedbackWithScreenshot(w, r, userID, message, metaBytes, workspaceID, reportType, severity, png)
		if err != nil {
			return
		}
	} else {
		fb, err = h.Queries.CreateFeedback(r.Context(), db.CreateFeedbackParams{
			UserID:      parseUUID(userID),
			Message:     message,
			Metadata:    metaBytes,
			WorkspaceID: workspaceID,
			Type:        pgtype.Text{String: reportType, Valid: reportType != ""},
			Severity:    pgtype.Text{String: severity, Valid: severity != ""},
		})
		if err != nil {
			slog.Warn("create feedback failed", append(logger.RequestAttrs(r), "error", err)...)
			writeError(w, http.StatusInternalServerError, "failed to submit feedback")
			return
		}
	}

	slog.Info("feedback submitted", append(logger.RequestAttrs(r), "feedback_id", uuidToString(fb.ID))...)

	triage := h.maybeCreateInsightsIssue(r, fb, userID, message, reportType, severity, host, req.URL, req.ClientLogs, png)

	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "general"
	}

	obsmetrics.RecordEvent(h.Analytics, h.Metrics, analytics.FeedbackSubmitted(
		userID,
		uuidToString(fb.WorkspaceID),
		kind,
		len(message),
		feedbackImageRegex.MatchString(message),
		platform,
		version,
		analytics.FeedbackReportDimensions{
			Type:     reportType,
			Severity: severity,
			Host:     hostLabel(host),
		},
	))

	resp := FeedbackResponse{
		ID:           uuidToString(fb.ID),
		CreatedAt:    timestampToString(fb.CreatedAt),
		TriageStatus: triage.Status,
	}
	if triage.IssueID != "" {
		resp.IssueID = &triage.IssueID
	}
	if triage.IssueIdentifier != "" {
		resp.IssueIdentifier = &triage.IssueIdentifier
	}
	writeJSON(w, http.StatusCreated, resp)
}

func hostLabel(host *FeedbackHostContext) string {
	if host == nil {
		return ""
	}
	return host.Host
}

func validFeedbackContext(context *FeedbackContext) bool {
	if context == nil {
		return true
	}
	return context.Kind == desktopRouteErrorFeedbackContextKind &&
		strings.TrimSpace(context.Trigger) != "" &&
		strings.TrimSpace(context.Error.Name) != "" &&
		strings.TrimSpace(context.Error.Message) != ""
}
