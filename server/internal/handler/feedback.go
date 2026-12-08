package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/logger"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// feedbackImageRegex is a coarse check for markdown image syntax ![alt](url).
// It exists only to set the `has_images` analytics flag — we don't need a
// full markdown parser; a false positive on a literal "![" in prose is
// acceptable for a support-triage signal.
var feedbackImageRegex = regexp.MustCompile(`!\[[^\]]*\]\([^)]+\)`)

const (
	feedbackMaxMessageLen                = 10000
	feedbackHourlyRateLimit              = 10
	desktopRouteErrorFeedbackContextKind = "desktop_route_error"
	// feedbackBodyLimit caps the request body at 64 KiB. Message is capped at
	// 10k chars separately; the extra budget covers JSON overhead, optional
	// request fields, and diagnostic context without letting an authenticated
	// client POST megabytes of junk into the metadata JSONB column.
	feedbackBodyLimit = 64 * 1024
)

// Report types / severities for the report-issue tracer (M-788 S1). Host
// context travels inside metadata.host (see FeedbackHostContext); type and
// severity are first-class columns for the Grafana board (M-787 S3).
var validFeedbackTypes = []string{"mmx", "workflow", "mcp", "other"}

var validFeedbackSeverities = []string{"low", "medium", "high", "critical"}

// feedbackTriageProjectIDEnv names the env var holding the Feedback project's
// UUID. Empty disables triage-card creation: the report is still stored.
const feedbackTriageProjectIDEnv = "FEEDBACK_TRIAGE_PROJECT_ID"

// feedbackTriageStatus is the workflow status a report card is filed in. The
// `community` workflow template provides it; a workspace whose Feedback
// project uses another workflow falls back to todo (no card leaves the lane).
const feedbackTriageStatus = "triage"

// FeedbackHostContext is the client-reported host the report came from. The
// client sniffs it (detectHost); shells register explicitly and sniffing is
// the fallback (M-787 plan). Stored under metadata.host, not as columns, so
// a new host value never needs a migration.
type FeedbackHostContext struct {
	Host      string `json:"host"`
	Version   string `json:"version,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Route     string `json:"route,omitempty"`
	Viewport  string `json:"viewport,omitempty"`
	Theme     string `json:"theme,omitempty"`
}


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
	Message string `json:"message"`
	URL     string `json:"url"`
	// Kind is the coarse category the feedback picker stamps. The metric
	// label `multica_feedback_submitted_total{kind=...}` reads it via the
	// fixed allow-list in metrics.NormalizeFeedbackKind ("bug", "feature",
	// "general", "praise"); anything outside collapses to "other". Empty /
	// missing falls back to "general" so legacy clients that don't send the
	// field don't blackhole the metric.
	Kind        string               `json:"kind"`
	WorkspaceID *string              `json:"workspace_id,omitempty"`
	Context     *FeedbackContext     `json:"context,omitempty"`
	// Type is the report-issue tracer category (M-788 S1): mmx, workflow,
	// mcp, other. Optional; legacy clients omit it and the column stays NULL.
	Type *string `json:"type,omitempty"`
	// Severity is optional (low, medium, high, critical). NULL when unset.
	Severity *string `json:"severity,omitempty"`
	// Host is the client-sniffed host context (detectHost). Stored under
	// metadata.host so new hosts never need a migration.
	Host *FeedbackHostContext `json:"host,omitempty"`
}

type FeedbackResponse struct {
	ID        string `json:"id"`
	CreatedAt string `json:"created_at"`
}

func (h *Handler) CreateFeedback(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, feedbackBodyLimit)
	var req CreateFeedbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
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
	reportType, ok := normalizeOptionalEnum(derefFeedbackString(req.Type), validFeedbackTypes)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid type: must be one of mmx, workflow, mcp, other")
		return
	}
	severity, ok := normalizeOptionalEnum(derefFeedbackString(req.Severity), validFeedbackSeverities)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid severity: must be one of low, medium, high, critical")
		return
	}
	host := normalizeFeedbackHost(req.Host)

	// Per-user rate limit: hourly cap on feedback submissions. DB-backed so it
	// survives process restarts and works across multiple instances without a
	// shared cache — cost is one cheap indexed count per submit.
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
	if host != nil {
		metadata["host"] = host
	}
	metaBytes, err := json.Marshal(metadata)
	if err != nil {
		// The map contains only known JSON-compatible values, but fall through
		// with an empty object rather than 500ing on non-critical metadata.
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

	fb, err := h.Queries.CreateFeedback(r.Context(), db.CreateFeedbackParams{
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

	// The same bounded dimensions the Prometheus counter carries go on the
	// structured log line, so the Loki copy of a report is filterable by
	// type / severity / host (M-787 S3).
	hostLabel := ""
	if host != nil {
		hostLabel = host.Host
	}
	slog.Info("feedback submitted", append(logger.RequestAttrs(r),
		"feedback_id", uuidToString(fb.ID),
		"type", reportType,
		"severity", severity,
		"host", hostLabel,
	)...)

	// Best-effort triage card: a report with type/severity filed from a
	// workspace whose Feedback project is configured gets its own card in the
	// `triage` status. The report is already stored above, so a card failure
	// must not fail the submission — it only skips the back-link.
	h.maybeCreateFeedbackTriageCard(r, fb, userID, message, reportType, severity, host)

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
			Host:     hostLabel,
		},
	))

	writeJSON(w, http.StatusCreated, FeedbackResponse{
		ID:        uuidToString(fb.ID),
		CreatedAt: timestampToString(fb.CreatedAt),
	})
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

// derefFeedbackString trims an optional string pointer; nil/blank → "".
func derefFeedbackString(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

// normalizeOptionalEnum lowercases an optional enum value; "" stays "" (NULL
// column) and anything outside the allow-list reports false.
func normalizeOptionalEnum(value string, allow []string) (string, bool) {
	if value == "" {
		return "", true
	}
	lowered := strings.ToLower(value)
	for _, a := range allow {
		if lowered == a {
			return lowered, true
		}
	}
	return "", false
}

// normalizeFeedbackHost trims the client-sent host context; nil in → nil out,
// blank host → nil (no sniffed value worth storing).
func normalizeFeedbackHost(host *FeedbackHostContext) *FeedbackHostContext {
	if host == nil {
		return nil
	}
	out := &FeedbackHostContext{
		Host:      strings.TrimSpace(host.Host),
		Version:   strings.TrimSpace(host.Version),
		Workspace: strings.TrimSpace(host.Workspace),
		Route:     strings.TrimSpace(host.Route),
		Viewport:  strings.TrimSpace(host.Viewport),
		Theme:     strings.TrimSpace(host.Theme),
	}
	if out.Host == "" {
		return nil
	}
	return out
}

// maybeCreateFeedbackTriageCard files the report as a card in the configured
// Feedback project's `triage` status and links it back to the feedback row.
// Failures are logged, never surfaced: the report itself is already stored.
func (h *Handler) maybeCreateFeedbackTriageCard(r *http.Request, fb db.Feedback, userID, message, reportType, severity string, host *FeedbackHostContext) {
	if h.IssueService == nil {
		return
	}
	projectID := strings.TrimSpace(os.Getenv(feedbackTriageProjectIDEnv))
	if projectID == "" || !fb.WorkspaceID.Valid {
		return
	}
	var projectUUID pgtype.UUID
	if err := projectUUID.Scan(projectID); err != nil || !projectUUID.Valid {
		slog.Warn("invalid feedback triage project id", append(logger.RequestAttrs(r), "error", err)...)
		return
	}
	title := feedbackTriageTitle(message)
	var desc strings.Builder
	desc.WriteString(message)
	if reportType != "" {
		desc.WriteString("\n\ntype: " + reportType)
	}
	if severity != "" {
		desc.WriteString("\nseverity: " + severity)
	}
	if host != nil {
		desc.WriteString("\nhost: " + host.Host)
		if host.Version != "" {
			desc.WriteString(" " + host.Version)
		}
		if host.Route != "" {
			desc.WriteString("\nroute: " + host.Route)
		}
		if host.Viewport != "" {
			desc.WriteString("\nviewport: " + host.Viewport)
		}
		if host.Theme != "" {
			desc.WriteString("\ntheme: " + host.Theme)
		}
	}
	res, err := h.IssueService.Create(r.Context(), service.IssueCreateParams{
		WorkspaceID: fb.WorkspaceID,
		Title:       title,
		Description: pgtype.Text{String: desc.String(), Valid: true},
		Status:      h.feedbackTriageStatus(r.Context(), fb.WorkspaceID, projectUUID),
		Priority:    "none",
		CreatorType: "member",
		CreatorID:   parseUUID(userID),
		ProjectID:   projectUUID,
	}, service.IssueCreateOpts{})
	if err != nil {
		slog.Warn("create feedback triage card failed", append(logger.RequestAttrs(r), "error", err, "feedback_id", uuidToString(fb.ID))...)
		return
	}
	if _, err := h.Queries.LinkFeedbackIssue(r.Context(), db.LinkFeedbackIssueParams{
		ID:      fb.ID,
		IssueID: res.Issue.ID,
	}); err != nil {
		slog.Warn("link feedback to triage card failed", append(logger.RequestAttrs(r), "error", err, "feedback_id", uuidToString(fb.ID))...)
	}
}

// feedbackTriageTitle derives a card title from the report's first line,
// capped so a pasted log dump does not become a kilometer-long title.
func feedbackTriageTitle(message string) string {
	first := message
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimSpace(first)
	const maxTitleRunes = 120
	runes := []rune(first)
	if len(runes) > maxTitleRunes {
		first = string(runes[:maxTitleRunes]) + "…"
	}
	if first == "" {
		return "Issue report"
	}
	return first
}


// feedbackTriageStatus returns "triage" when the Feedback project's workflow
// lists it, else "todo". Uses the catalog directly (no HTTP status write, so
// no resolveIssueStatusKey which writes errors to a response).
func (h *Handler) feedbackTriageStatus(ctx context.Context, workspaceID, projectID pgtype.UUID) string {
	def, _, err := issueworkflow.ForProject(ctx, h.Queries, workspaceID, projectID)
	if err != nil || def == nil {
		return "todo"
	}
	if def.Has(feedbackTriageStatus) {
		return feedbackTriageStatus
	}
	return "todo"
}
