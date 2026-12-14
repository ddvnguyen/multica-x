package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/logger"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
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
	// feedbackBodyLimit caps a JSON report body at 64 KiB. Message is capped at
	// 10k chars separately; the extra budget covers JSON overhead, optional
	// request fields, and diagnostic context without letting an authenticated
	// client POST megabytes of junk into the metadata JSONB column.
	feedbackBodyLimit = 64 * 1024
	// feedbackMultipartLimit caps the whole multipart report (JSON fields +
	// PNG). The PNG itself is capped separately at feedbackScreenshotMaxBytes;
	// the margin covers the JSON part, client logs, and multipart framing.
	feedbackMultipartLimit = 6 * 1024 * 1024
	// feedbackScreenshotMaxBytes caps the uploaded PNG at 5 MiB. The client
	// downscales (max edge ~1600px) before upload; anything larger is a
	// misuse, not a screenshot.
	feedbackScreenshotMaxBytes = 5 * 1024 * 1024
	// feedbackClientLogsMaxChars caps the client-log buffer stored in metadata
	// at 32 KiB of JSON. The ring buffer is already capped client-side (~50
	// errors/warns, ~30 API calls); this is the backstop against a hostile or
	// buggy client stuffing the JSONB column.
	feedbackClientLogsMaxChars = 32 * 1024
	// feedbackScreenshotRetentionDays is the default file lifetime: the PNG is
	// deleted purge_after = created + 60d; marking triaged resets it to
	// triaged_at + 3d (see MarkFeedbackTriaged callers).
	feedbackScreenshotRetentionDays = 60
	// feedbackScreenshotTriagedRetentionDays is the file lifetime after the
	// linked card leaves triage: triaged_at + 3d. The text row is kept.
	feedbackScreenshotTriagedRetentionDays = 3
	// feedbackTriageClientLogsMaxChars bounds the client-log excerpt copied
	// into the triage card: the full (already 32 KiB-capped) buffer stays in
	// feedback.metadata.client_logs; the card only needs enough lines to see
	// the failure without turning the description into a log dump.
	feedbackTriageClientLogsMaxChars = 4000
)

// FeedbackClientLogs is the capped prod ring-buffer the report modal attaches
// on submit (M-789 S2): recent console errors/warns, uncaught errors, and
// recent API calls, redacted client-side. Stored under metadata.client_logs;
// never a column, so the shape can grow without a migration.
type FeedbackClientLogs struct {
	Errors []FeedbackClientLogError `json:"errors,omitempty"`
	API    []FeedbackClientAPICall  `json:"api,omitempty"`
}

// FeedbackClientLogError is one console or uncaught error line.
type FeedbackClientLogError struct {
	At      int64  `json:"at"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

// FeedbackClientAPICall is one recent API call (method + redacted path +
// outcome). No bodies: paths and statuses diagnose "the app failed here"
// without shipping request payloads to the feedback row.
type FeedbackClientAPICall struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Status   *int   `json:"status,omitempty"`
	Duration int64  `json:"duration_ms,omitempty"`
}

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
	Kind        string           `json:"kind"`
	WorkspaceID *string          `json:"workspace_id,omitempty"`
	Context     *FeedbackContext `json:"context,omitempty"`
	// Type is the report-issue tracer category (M-788 S1): mmx, workflow,
	// mcp, other. Optional; legacy clients omit it and the column stays NULL.
	Type *string `json:"type,omitempty"`
	// Severity is optional (low, medium, high, critical). NULL when unset.
	Severity *string `json:"severity,omitempty"`
	// Host is the client-sniffed host context (detectHost). Stored under
	// metadata.host so new hosts never need a migration.
	Host *FeedbackHostContext `json:"host,omitempty"`
	// ClientLogs is the capped prod ring-buffer (recent console errors/warns,
	// uncaught errors, recent API calls), redacted client-side. Stored under
	// metadata.client_logs, truncated server-side to feedbackClientLogsMaxChars.
	ClientLogs *FeedbackClientLogs `json:"client_logs,omitempty"`
}

type FeedbackResponse struct {
	ID        string `json:"id"`
	CreatedAt string `json:"created_at"`
	// The triage fields below are additive (M-827): older clients ignore
	// them, newer ones link straight to the card and can tell "no card by
	// design" (unconfigured) from "the card failed to file" (failed).
	IssueID         *string `json:"issue_id,omitempty"`
	IssueIdentifier *string `json:"issue_identifier,omitempty"`
	TriageStatus    string  `json:"triage_status,omitempty"`
}

// Triage outcomes reported on the POST response. `unconfigured` covers every
// report that is not supposed to get a card (legacy Help-menu feedback with no
// type, no triage project resolved) and `failed` a card that should exist but
// could not be filed, so neither is a silent no-op.
const (
	feedbackTriageFiled        = "filed"
	feedbackTriageUnconfigured = "unconfigured"
	feedbackTriageFailed       = "failed"
)

// feedbackTriageOutcome is what happened to a report's triage card.
type feedbackTriageOutcome struct {
	IssueID         string
	IssueIdentifier string
	Status          string
}

func (h *Handler) CreateFeedback(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	// S2 multipart: the report modal sends FormData (JSON part + optional PNG)
	// when a screenshot is attached; legacy and screenshot-less reports stay
	// JSON. The screenshot must not count against the 64 KiB JSON cap, so the
	// body limit is chosen per content type.
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		h.createFeedbackMultipart(w, r, userID)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, feedbackBodyLimit)
	var req CreateFeedbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	h.storeFeedbackReport(w, r, userID, req, nil)
}

// createFeedbackMultipart parses an S2 report upload: a `report` JSON part
// plus an optional `screenshot` PNG part. The PNG is validated (magic bytes,
// size) before the row is stored, so a rejected upload never leaves a
// screenshot-less orphan row behind.
func (h *Handler) createFeedbackMultipart(w http.ResponseWriter, r *http.Request, userID string) {
	r.Body = http.MaxBytesReader(w, r.Body, feedbackMultipartLimit)
	if err := r.ParseMultipartForm(feedbackMultipartLimit); err != nil {
		writeError(w, http.StatusBadRequest, "invalid multipart form")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	var req CreateFeedbackRequest
	if raw := r.FormValue("report"); raw == "" {
		writeError(w, http.StatusBadRequest, "missing report field")
		return
	} else if err := json.Unmarshal([]byte(raw), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid report JSON")
		return
	}

	var png []byte
	if files := r.MultipartForm.File["screenshot"]; len(files) > 0 {
		fh := files[0]
		if fh.Size > feedbackScreenshotMaxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "screenshot too large")
			return
		}
		f, err := fh.Open()
		if err != nil {
			writeError(w, http.StatusBadRequest, "failed to read screenshot")
			return
		}
		defer f.Close()
		// LimitReader enforces the cap even when the client lies in the header.
		buf, err := io.ReadAll(io.LimitReader(f, feedbackScreenshotMaxBytes+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "failed to read screenshot")
			return
		}
		if int64(len(buf)) > feedbackScreenshotMaxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "screenshot too large")
			return
		}
		if !isPNGMagic(buf) {
			writeError(w, http.StatusBadRequest, "screenshot must be a PNG")
			return
		}
		png = buf
	}
	h.storeFeedbackReport(w, r, userID, req, png)
}

func isPNGMagic(buf []byte) bool {
	return len(buf) >= 8 &&
		buf[0] == 0x89 && buf[1] == 0x50 && buf[2] == 0x4E && buf[3] == 0x47 &&
		buf[4] == 0x0D && buf[5] == 0x0A && buf[6] == 0x1A && buf[7] == 0x0A
}

// storeFeedbackReport validates and stores one report for both transports
// (JSON and multipart). png is nil unless a validated PNG was attached. The
// object is uploaded before the row insert, so a failed upload rejects the
// report instead of leaving a row pointing at a missing file.
func (h *Handler) storeFeedbackReport(w http.ResponseWriter, r *http.Request, userID string, req CreateFeedbackRequest, png []byte) {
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
	if req.ClientLogs != nil {
		if logsJSON, err := json.Marshal(req.ClientLogs); err == nil {
			if len(logsJSON) > feedbackClientLogsMaxChars {
				logsJSON = logsJSON[:feedbackClientLogsMaxChars]
			}
			var logsRaw json.RawMessage = logsJSON
			metadata["client_logs"] = logsRaw
		} else {
			slog.Warn("marshal feedback client logs failed", append(logger.RequestAttrs(r), "error", err)...)
		}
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

	// Screenshot upload (multipart only): the object lands first under
	// feedback/<yyyy-mm>/<id>.png; the row stores the key. Storage
	// misconfiguration rejects the whole report with 502 — a report that
	// claims a screenshot it doesn't have is worse than no report, and the
	// client retries without the attachment. `screenshot_path` holds the
	// storage key (S3 or local), not a URL; reads go through the auth-gated
	// GET so revoking workspace membership revokes the image too.
	screenshotKey := ""
	if len(png) > 0 {
		if h.Storage == nil {
			slog.Warn("feedback screenshot rejected: storage not configured", logger.RequestAttrs(r)...)
			writeError(w, http.StatusBadGateway, "screenshot storage not configured")
			return
		}
		now := time.Now().UTC()
		screenshotKey = fmt.Sprintf("feedback/%04d-%02d/%s.png", now.Year(), int(now.Month()), uuid.NewString())
		if _, err := h.Storage.Upload(r.Context(), screenshotKey, png, "image/png", "screenshot.png"); err != nil {
			slog.Warn("feedback screenshot upload failed", append(logger.RequestAttrs(r), "error", err)...)
			writeError(w, http.StatusBadGateway, "failed to store screenshot")
			return
		}
	}

	var fb db.Feedback
	if screenshotKey != "" {
		purgeAfter := pgtype.Timestamptz{Time: time.Now().UTC().AddDate(0, 0, feedbackScreenshotRetentionDays), Valid: true}
		fb, err = h.Queries.CreateFeedbackWithScreenshot(r.Context(), db.CreateFeedbackWithScreenshotParams{
			UserID:         parseUUID(userID),
			Message:        message,
			Metadata:       metaBytes,
			WorkspaceID:    workspaceID,
			Type:           pgtype.Text{String: reportType, Valid: reportType != ""},
			Severity:       pgtype.Text{String: severity, Valid: severity != ""},
			ScreenshotPath: pgtype.Text{String: screenshotKey, Valid: true},
			PurgeAfter:     purgeAfter,
		})
	} else {
		fb, err = h.Queries.CreateFeedback(r.Context(), db.CreateFeedbackParams{
			UserID:      parseUUID(userID),
			Message:     message,
			Metadata:    metaBytes,
			WorkspaceID: workspaceID,
			Type:        pgtype.Text{String: reportType, Valid: reportType != ""},
			Severity:    pgtype.Text{String: severity, Valid: severity != ""},
		})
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
	// must not fail the submission — the response reports it instead.
	triage := h.maybeCreateFeedbackTriageCard(r, fb, userID, message, reportType, severity, host, req.URL, req.ClientLogs)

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
//
// S2 gating (M-789 folded decision): only report-issue reports (type != "")
// file cards. Legacy /api/feedback posts (Help-menu feedback, no type) stay
// card-less — every praise message filing a triage card was the noise the
// gate removes. The card is assigned to the Feedback project's own lead
// (agent or member), so triage lands in someone's queue instead of the
// unassigned void.
//
// The card body carries the report evidence (context block, screenshot link,
// bounded client-log excerpt — see feedbackTriageDescription), and the outcome
// rides back on the POST response so a client can link to the card and a
// report with no card is distinguishable from one whose card failed.
func (h *Handler) feedbackTriageSettingsForWorkspace(ctx context.Context, ws pgtype.UUID) (feedbackTriageSettings, map[string]any, bool) {
	if !ws.Valid {
		return feedbackTriageSettings{}, nil, false
	}
	wsRow, err := h.Queries.GetWorkspace(ctx, ws)
	if err != nil {
		return feedbackTriageSettings{}, nil, false
	}
	raw, ok := settingValue(wsRow.Settings, "feedback_triage")
	if !ok {
		return feedbackTriageSettings{}, nil, false
	}
	rawMap, _ := raw.(map[string]any)
	encoded, err := json.Marshal(raw)
	if err != nil {
		return feedbackTriageSettings{}, rawMap, false
	}
	var settings feedbackTriageSettings
	if err := json.Unmarshal(encoded, &settings); err != nil {
		return feedbackTriageSettings{}, rawMap, false
	}
	return settings, rawMap, true
}

type feedbackTriageSettings struct {
	Enabled           bool              `json:"enabled"`
	DefaultProjectID  string            `json:"default_project_id"`
	RoutesByType      map[string]string `json:"routes_by_type"`
	TriagerType       string            `json:"triager_type"`
	TriagerID         string            `json:"triager_id"`
	TriageStatus      string            `json:"triage_status"`
	TargetWorkspaceID string            `json:"target_workspace_id"`
}

func triagerDispatchable(ag db.Agent) bool {
	if ag.ArchivedAt.Valid {
		return false
	}
	if ag.Subtype == "role" && (!ag.TierRole.Valid || strings.TrimSpace(ag.TierRole.String) == "") {
		return false
	}
	return true
}

// maybeCreateFeedbackTriageCard files the report as a card in the configured
// Feedback project's triage status and links it back to the feedback row.
// Failures are logged, never surfaced: the report itself is already stored.
//
// S2 gating (M-789 folded decision): only report-issue reports (type != "")
// file cards. Legacy /api/feedback posts (Help-menu feedback, no type) stay
// card-less. The card is assigned to the configured triager (or the target
// project's lead when unset), subject to the archived/undispatchable guard;
// an invalid triager still yields an unassigned card plus a warning note and
// a metric increment, never a silent skip.
func (h *Handler) maybeCreateFeedbackTriageCard(r *http.Request, fb db.Feedback, userID, message, reportType, severity string, host *FeedbackHostContext, url string, clientLogs *FeedbackClientLogs) feedbackTriageOutcome {
	if h.IssueService == nil {
		return feedbackTriageOutcome{Status: feedbackTriageUnconfigured}
	}
	if reportType == "" {
		return feedbackTriageOutcome{Status: feedbackTriageUnconfigured}
	}
	if !fb.WorkspaceID.Valid {
		return feedbackTriageOutcome{Status: feedbackTriageUnconfigured}
	}

	sourceWS := fb.WorkspaceID
	settings, rawSettings, hasSettings := h.feedbackTriageSettingsForWorkspace(r.Context(), sourceWS)
	enabled := true
	if hasSettings {
		if v, present := rawSettings["enabled"]; present {
			if b, ok := v.(bool); ok {
				enabled = b
			}
		}
	}
	if hasSettings && !enabled {
		return feedbackTriageOutcome{Status: feedbackTriageUnconfigured}
	}

	targetWS := sourceWS
	if hasSettings && settings.TargetWorkspaceID != "" {
		if u, err := uuid.Parse(settings.TargetWorkspaceID); err == nil {
			targetWS = pgtype.UUID{Bytes: u, Valid: true}
		}
	}

	// Resolve project id: routes_by_type[type] -> default_project_id -> env.
	projectIDStr := ""
	if hasSettings {
		if v, ok := settings.RoutesByType[reportType]; ok && strings.TrimSpace(v) != "" {
			projectIDStr = strings.TrimSpace(v)
		} else if strings.TrimSpace(settings.DefaultProjectID) != "" {
			projectIDStr = strings.TrimSpace(settings.DefaultProjectID)
		}
	}
	if projectIDStr == "" {
		projectIDStr = strings.TrimSpace(os.Getenv(feedbackTriageProjectIDEnv))
	}
	if projectIDStr == "" {
		return feedbackTriageOutcome{Status: feedbackTriageUnconfigured}
	}
	var projectUUID pgtype.UUID
	if err := projectUUID.Scan(projectIDStr); err != nil || !projectUUID.Valid {
		slog.Warn("invalid feedback triage project id", append(logger.RequestAttrs(r), "error", err)...)
		if h.Metrics != nil {
			h.Metrics.RecordFeedbackTriageFailed("unconfigured")
		}
		return feedbackTriageOutcome{Status: feedbackTriageFailed}
	}
	proj, err := h.Queries.GetProjectInWorkspace(r.Context(), db.GetProjectInWorkspaceParams{ID: projectUUID, WorkspaceID: targetWS})
	projectUnknown := false
	if err != nil {
		slog.Warn("feedback triage project lookup failed", append(logger.RequestAttrs(r), "error", err)...)
		projectUnknown = true
		proj = db.Project{}
		projectUUID = pgtype.UUID{}
	}

	// Triager resolution.
	triagerType := "agent"
	if hasSettings && strings.TrimSpace(settings.TriagerType) != "" {
		triagerType = strings.TrimSpace(settings.TriagerType)
	}
	triagerIDStr := ""
	if hasSettings {
		triagerIDStr = strings.TrimSpace(settings.TriagerID)
	}
	if triagerIDStr == "" && proj.LeadID.Valid {
		triagerIDStr = uuidToString(proj.LeadID)
		if proj.LeadType.Valid && proj.LeadType.String != "" {
			triagerType = proj.LeadType.String
		}
	}

	// Determine validity + failure reason.
	failureReason := ""
	triagerValid := false
	if projectUnknown {
		failureReason = "unconfigured"
	} else if triagerIDStr == "" {
		failureReason = "unconfigured"
	} else if triagerType == "agent" {
		ag, err := h.Queries.GetAgent(r.Context(), parseUUID(triagerIDStr))
		if err != nil || ag.WorkspaceID != targetWS || !triagerDispatchable(ag) {
			failureReason = "archived_triager"
		} else {
			triagerValid = true
		}
	} else {
		// member triager: no archived check; treat as valid
		triagerValid = true
	}

	status := "todo"
	if projectUUID.Valid {
		status = h.feedbackTriageStatus(r.Context(), targetWS, projectUUID)
		if hasSettings && strings.TrimSpace(settings.TriageStatus) != "" {
			status = strings.TrimSpace(settings.TriageStatus)
		}
	}

	title := feedbackTriageTitle(message)
	description := feedbackTriageDescription(fb, message, reportType, severity, host, url, clientLogs)
	params := service.IssueCreateParams{
		WorkspaceID: targetWS,
		Title:       title,
		Description: pgtype.Text{String: description, Valid: true},
		Status:      status,
		Priority:    "none",
		CreatorType: "member",
		CreatorID:   parseUUID(userID),
		ProjectID:   projectUUID,
	}
	if triagerIDStr != "" && triagerValid {
		params.AssigneeID = parseUUID(triagerIDStr)
		params.AssigneeType = pgtype.Text{String: triagerType, Valid: true}
	}

	res, err := h.IssueService.Create(r.Context(), params, service.IssueCreateOpts{})
	if err != nil {
		slog.Warn("create feedback triage card failed", append(logger.RequestAttrs(r), "error", err, "feedback_id", uuidToString(fb.ID))...)
		if h.Metrics != nil {
			h.Metrics.RecordFeedbackTriageFailed("create_failed")
		}
		return feedbackTriageOutcome{Status: feedbackTriageFailed}
	}
	if _, err := h.Queries.LinkFeedbackIssue(r.Context(), db.LinkFeedbackIssueParams{
		ID:      fb.ID,
		IssueID: res.Issue.ID,
	}); err != nil {
		slog.Warn("link feedback to triage card failed", append(logger.RequestAttrs(r), "error", err, "feedback_id", uuidToString(fb.ID))...)
	}

	if failureReason != "" {
		if h.Metrics != nil {
			h.Metrics.RecordFeedbackTriageFailed(failureReason)
		}
		warning := "⚠️ Feedback triage misconfigured: " + failureReason + ". Card filed unassigned."
		_, _ = h.Queries.CreateComment(r.Context(), db.CreateCommentParams{
			ID:          dbid.NewV7(),
			IssueID:     res.Issue.ID,
			WorkspaceID: res.Issue.WorkspaceID,
			AuthorType:  "system",
			AuthorID:    pgtype.UUID{Valid: true},
			Content:     warning,
			Type:        "system",
		})
	}

	return feedbackTriageOutcome{
		IssueID:         uuidToString(res.Issue.ID),
		IssueIdentifier: service.IssueIdentifier(h.getIssuePrefix(r.Context(), res.Issue.WorkspaceID), res.Issue.Number),
		Status:          feedbackTriageFiled,
	}
}

// feedbackTriageDescription builds the card body: the reporter's message, the
// structured context block a triager needs to reproduce the report, the
// screenshot when one was stored, and a bounded client-log excerpt. The
// feedback row keeps the full (32 KiB-capped) logs in metadata; the card is a
// pointer, not the archive.
func feedbackTriageDescription(fb db.Feedback, message, reportType, severity string, host *FeedbackHostContext, url string, clientLogs *FeedbackClientLogs) string {
	feedbackID := uuidToString(fb.ID)
	var b strings.Builder
	b.WriteString(message)

	b.WriteString("\n\n### Report context\n")
	for _, line := range [][2]string{
		{"feedback_id", feedbackID},
		{"type", reportType},
		{"severity", severity},
	} {
		if line[1] != "" {
			b.WriteString("- " + line[0] + ": `" + line[1] + "`\n")
		}
	}
	if host != nil {
		version := host.Host
		if host.Version != "" {
			version += " " + host.Version
		}
		for _, line := range [][2]string{
			{"host", version},
			{"route", host.Route},
			{"viewport", host.Viewport},
			{"theme", host.Theme},
		} {
			if strings.TrimSpace(line[1]) != "" {
				b.WriteString("- " + line[0] + ": `" + line[1] + "`\n")
			}
		}
	}
	if strings.TrimSpace(url) != "" {
		b.WriteString("- url: " + strings.TrimSpace(url) + "\n")
	}

	if fb.ScreenshotPath.Valid && fb.ScreenshotPath.String != "" {
		b.WriteString("\n![Report screenshot](/api/feedback/" + feedbackID + "/screenshot?sig=" + feedbackScreenshotSig(feedbackID) + ")\n")
	}

	if excerpt, summary := feedbackTriageClientLogsExcerpt(clientLogs); excerpt != "" {
		b.WriteString("\n<details><summary>Client logs (" + summary + ")</summary>\n\n")
		b.WriteString("```json\n" + excerpt + "\n```\n\n</details>\n")
	}
	return b.String()
}

// feedbackTriageClientLogsExcerpt renders the bounded client-log block for a
// card: counts for the summary, then the JSON truncated to
// feedbackTriageClientLogsMaxChars. Both empty for a report without logs.
func feedbackTriageClientLogsExcerpt(logs *FeedbackClientLogs) (excerpt, summary string) {
	if logs == nil || (len(logs.Errors) == 0 && len(logs.API) == 0) {
		return "", ""
	}
	raw, err := json.Marshal(logs)
	if err != nil {
		return "", ""
	}
	cut := false
	if len(raw) > feedbackTriageClientLogsMaxChars {
		raw = raw[:feedbackTriageClientLogsMaxChars]
		cut = true
	}
	summary = fmt.Sprintf("%d errors, %d API calls", len(logs.Errors), len(logs.API))
	if cut {
		summary += ", truncated; full JSON in the feedback row"
	}
	return string(raw), summary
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

// GetFeedbackScreenshot serves a report's PNG through the existing storage
// backend (S3 or local). Auth-gated twice: the caller must be authenticated
// (route sits inside the authed group) and must belong to the report's
// workspace, so removing a member revokes their image access with the
// membership itself. No-store: membership can change between views and the
// file can be purged by the retention sweeper.
func feedbackScreenshotSig(feedbackID string) string {
	key := hmac.New(sha256.New, auth.JWTSecret())
	key.Write([]byte("feedback-screenshot-v1"))
	derived := key.Sum(nil)
	mac := hmac.New(sha256.New, derived)
	mac.Write([]byte(feedbackID))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) GetFeedbackScreenshot(w http.ResponseWriter, r *http.Request) {
	feedbackID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "feedback id")
	if !ok {
		return
	}
	fb, err := h.Queries.GetFeedback(r.Context(), feedbackID)
	if err != nil {
		writeError(w, http.StatusNotFound, "feedback not found")
		return
	}
	if !fb.ScreenshotPath.Valid || fb.ScreenshotPath.String == "" {
		writeError(w, http.StatusNotFound, "no screenshot attached")
		return
	}
	// Auth: either a normal session/PAT (same-origin or bearer) with
	// source-workspace membership, or a signed capability URL (for cross-origin
	// <img> in dsh shadow-roots / VS Code webviews where cookies/headers
	// cannot be attached).
	providedSig := r.URL.Query().Get("sig")
	expectedSig := feedbackScreenshotSig(uuidToString(feedbackID))
	signedOK := hmac.Equal([]byte(providedSig), []byte(expectedSig))
	if !signedOK {
		if providedSig != "" {
			// A capability URL that was supplied but does not verify is treated
			// as a missing report: do not fall back to session auth, and do not
			// reveal whether the id exists.
			writeError(w, http.StatusNotFound, "feedback not found")
			return
		}
		if _, ok := requireUserID(w, r); !ok {
			return
		}
		if fb.WorkspaceID.Valid {
			if _, ok := h.requireWorkspaceMember(w, r, uuidToString(fb.WorkspaceID), "feedback not found"); !ok {
				return
			}
		}
	} else if fb.WorkspaceID.Valid {
		// Even signed URLs are scoped to the report's source workspace at
		// signing time; nothing further to check here.
	}
	if h.Storage == nil {
		writeError(w, http.StatusBadGateway, "screenshot storage not configured")
		return
	}
	key := fb.ScreenshotPath.String
	if strings.Contains(key, "..") {
		slog.Warn("feedback screenshot path traversal refused", logger.RequestAttrs(r)...)
		writeError(w, http.StatusNotFound, "feedback not found")
		return
	}
	reader, err := h.Storage.GetReader(r.Context(), key)
	if err != nil {
		slog.Warn("feedback screenshot read failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusNotFound, "screenshot not found")
		return
	}
	defer reader.Close()
	body, err := io.ReadAll(io.LimitReader(reader, feedbackScreenshotMaxBytes+1))
	if err != nil {
		slog.Warn("feedback screenshot stream failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusBadGateway, "failed to read screenshot")
		return
	}
	if int64(len(body)) > feedbackScreenshotMaxBytes {
		writeError(w, http.StatusBadGateway, "screenshot too large")
		return
	}
	if !isPNGMagic(body) {
		slog.Warn("feedback screenshot stored bytes are not PNG", logger.RequestAttrs(r)...)
		writeError(w, http.StatusBadGateway, "stored screenshot invalid")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if _, err := w.Write(body); err != nil {
		slog.Warn("feedback screenshot write failed", append(logger.RequestAttrs(r), "error", err)...)
	}
}

// sweepFeedbackScreenshotStore is the storage surface the retention sweeper
// needs: delete-by-key with the error surfaced so a failed delete retries
// next round instead of nulling the path on a file that still exists.
// *storage.Storage satisfies it; tests stub it.
type sweepFeedbackScreenshotStore interface {
	DeleteObject(ctx context.Context, key string) error
}

// SweepFeedbackScreenshots deletes retention-expired PNG objects and nulls
// their paths, keeping the text rows. Bounded per round (limit); the sweeper
// calls it on its tick. Returns the number of files actually deleted.
func SweepFeedbackScreenshots(ctx context.Context, queries *db.Queries, store sweepFeedbackScreenshotStore, limit int32) (int, error) {
	rows, err := queries.ListExpiredFeedbackScreenshots(ctx, limit)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, row := range rows {
		key := ""
		if row.ScreenshotPath.Valid {
			key = row.ScreenshotPath.String
		}
		if key == "" || strings.Contains(key, "..") {
			continue
		}
		if err := store.DeleteObject(ctx, key); err != nil {
			slog.Warn("feedback screenshot sweep delete failed", "feedback_id", uuidToString(row.ID), "key", key, "error", err)
			continue
		}
		if err := queries.ClearFeedbackScreenshot(ctx, row.ID); err != nil {
			slog.Warn("feedback screenshot sweep clear failed", "feedback_id", uuidToString(row.ID), "error", err)
			continue
		}
		deleted++
	}
	return deleted, nil
}

// feedbackHostFromMetadata pulls the stored host context out of a feedback
// row's metadata column, or nil when the report carried none. The queue reads
// rows (not the PATCH payload) so the host badge never costs a second query.
func feedbackHostFromMetadata(raw []byte) *FeedbackHostContext {
	if len(raw) == 0 {
		return nil
	}
	var metadata map[string]any
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return nil
	}
	v, ok := metadata["host"].(map[string]any)
	if !ok {
		return nil
	}
	host := &FeedbackHostContext{}
	if s, ok := v["host"].(string); ok {
		host.Host = s
	}
	if s, ok := v["version"].(string); ok {
		host.Version = s
	}
	if s, ok := v["route"].(string); ok {
		host.Route = s
	}
	if s, ok := v["viewport"].(string); ok {
		host.Viewport = s
	}
	if s, ok := v["theme"].(string); ok {
		host.Theme = s
	}
	if host.Host == "" {
		return nil
	}
	return host
}

// FeedbackListItem is one row of the Reports queue (M-844).
type FeedbackListItem struct {
	ID                string `json:"id"`
	UserID            string `json:"user_id"`
	WorkspaceID       string `json:"workspace_id,omitempty"`
	Message           string `json:"message"`
	Type              string `json:"type,omitempty"`
	Severity          string `json:"severity,omitempty"`
	Status            string `json:"status"`
	CreatedAt         string `json:"created_at"`
	HasScreenshot     bool   `json:"has_screenshot"`
	IssueID           string `json:"issue_id,omitempty"`
	IssueIdentifier   string `json:"issue_identifier,omitempty"`
	IssueStatus       string `json:"issue_status,omitempty"`
	IssueAssigneeID   string `json:"issue_assignee_id,omitempty"`
	IssueAssigneeType string `json:"issue_assignee_type,omitempty"`
	// IssueWorkspaceSlug is the slug of the workspace the linked card lives in,
	// which is the triage target and not necessarily the reporter's workspace,
	// so the queue can link to the card without guessing a slug.
	IssueWorkspaceSlug string `json:"issue_workspace_slug,omitempty"`
	// Host is the client-sniffed host context, for the row's host badge.
	Host *FeedbackHostContext `json:"host,omitempty"`
}

// FeedbackDetail is the full report row (M-844).
type FeedbackDetail struct {
	ID              string         `json:"id"`
	UserID          string         `json:"user_id"`
	WorkspaceID     string         `json:"workspace_id,omitempty"`
	Message         string         `json:"message"`
	Metadata        map[string]any `json:"metadata"`
	Type            string         `json:"type,omitempty"`
	Severity        string         `json:"severity,omitempty"`
	Status          string         `json:"status"`
	CreatedAt       string         `json:"created_at"`
	TriagedAt       string         `json:"triaged_at,omitempty"`
	HasScreenshot   bool           `json:"has_screenshot"`
	ScreenshotURL   string         `json:"screenshot_url,omitempty"`
	IssueID         string         `json:"issue_id,omitempty"`
	IssueIdentifier string         `json:"issue_identifier,omitempty"`
	// See FeedbackListItem.IssueWorkspaceSlug.
	IssueWorkspaceSlug string `json:"issue_workspace_slug,omitempty"`
}

// ListFeedback serves GET /api/feedback.
func (h *Handler) ListFeedback(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := h.resolveWorkspaceID(r)
	if _, ok := h.requireWorkspaceMember(w, r, workspaceID, "feedback not found"); !ok {
		return
	}

	q := r.URL.Query()
	status := strings.TrimSpace(q.Get("status"))
	reportType := strings.TrimSpace(q.Get("type"))
	severity := strings.TrimSpace(q.Get("severity"))
	mine := strings.EqualFold(q.Get("mine"), "true") || q.Get("mine") == "1"
	limitStr := strings.TrimSpace(q.Get("limit"))
	limit := int32(50)
	if limitStr != "" {
		if n, err := strconv.Atoi(limitStr); err == nil && n > 0 && n <= 200 {
			limit = int32(n)
		}
	}

	params := db.ListFeedbackParams{
		WorkspaceID: parseUUID(workspaceID),
		Limit:       limit,
	}
	if status != "" {
		params.Status = pgtype.Text{String: status, Valid: true}
	}
	if reportType != "" {
		params.Type = pgtype.Text{String: reportType, Valid: true}
	}
	if severity != "" {
		params.Severity = pgtype.Text{String: severity, Valid: true}
	}
	if mine {
		params.UserID = parseUUID(userID)
	}
	cursor := strings.TrimSpace(q.Get("cursor"))
	if cursor != "" {
		// cursor format: <created_at_rfc3339>|<id>
		parts := strings.SplitN(cursor, "|", 2)
		if len(parts) == 2 {
			if t, err := time.Parse(time.RFC3339Nano, parts[0]); err == nil {
				params.CursorCreatedAt = pgtype.Timestamptz{Time: t, Valid: true}
				params.CursorID = parseUUID(parts[1])
			}
		}
	}

	rows, err := h.Queries.ListFeedback(r.Context(), params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list feedback")
		return
	}
	out := make([]FeedbackListItem, 0, len(rows))
	for _, row := range rows {
		item := FeedbackListItem{
			ID:            uuidToString(row.ID),
			UserID:        uuidToString(row.UserID),
			Message:       row.Message,
			Status:        row.Status,
			CreatedAt:     timestampToString(row.CreatedAt),
			HasScreenshot: row.ScreenshotPath.Valid && row.ScreenshotPath.String != "",
		}
		if row.WorkspaceID.Valid {
			item.WorkspaceID = uuidToString(row.WorkspaceID)
		}
		if row.Type.Valid {
			item.Type = row.Type.String
		}
		if row.Severity.Valid {
			item.Severity = row.Severity.String
		}
		if row.IssueID.Valid {
			item.IssueID = uuidToString(row.IssueID)
		}
		if v, ok := row.IssueIdentifier.(string); ok {
			item.IssueIdentifier = v
		}
		if row.IssueStatus.Valid {
			item.IssueStatus = row.IssueStatus.String
		}
		if row.IssueAssigneeID.Valid {
			item.IssueAssigneeID = uuidToString(row.IssueAssigneeID)
		}
		if row.IssueAssigneeType.Valid {
			item.IssueAssigneeType = row.IssueAssigneeType.String
		}
		if v, ok := row.IssueWorkspaceSlug.(string); ok {
			item.IssueWorkspaceSlug = v
		}
		item.Host = feedbackHostFromMetadata(row.Metadata)
		out = append(out, item)
	}
	// next cursor
	nextCursor := ""
	if len(rows) == int(limit) && len(rows) > 0 {
		last := rows[len(rows)-1]
		nextCursor = last.CreatedAt.Time.UTC().Format(time.RFC3339Nano) + "|" + uuidToString(last.ID)
	}
	resp := map[string]any{"items": out}
	if nextCursor != "" {
		resp["next_cursor"] = nextCursor
	}
	writeJSON(w, http.StatusOK, resp)
}

// GetFeedback serves GET /api/feedback/{id}.
func (h *Handler) GetFeedbackDetail(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	feedbackID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "feedback id")
	if !ok {
		return
	}
	fb, err := h.Queries.GetFeedback(r.Context(), feedbackID)
	if err != nil {
		writeError(w, http.StatusNotFound, "feedback not found")
		return
	}
	if fb.WorkspaceID.Valid {
		if _, ok := h.requireWorkspaceMember(w, r, uuidToString(fb.WorkspaceID), "feedback not found"); !ok {
			return
		}
	} else {
		// no workspace: only the submitter may read it
		if uuidToString(fb.UserID) != userID {
			writeError(w, http.StatusNotFound, "feedback not found")
			return
		}
	}

	var metadata map[string]any
	if len(fb.Metadata) > 0 {
		_ = json.Unmarshal(fb.Metadata, &metadata)
	}
	if metadata == nil {
		metadata = map[string]any{}
	}

	detail := FeedbackDetail{
		ID:            uuidToString(fb.ID),
		UserID:        uuidToString(fb.UserID),
		Message:       fb.Message,
		Metadata:      metadata,
		Status:        fb.Status,
		CreatedAt:     timestampToString(fb.CreatedAt),
		HasScreenshot: fb.ScreenshotPath.Valid && fb.ScreenshotPath.String != "",
	}
	if fb.WorkspaceID.Valid {
		detail.WorkspaceID = uuidToString(fb.WorkspaceID)
	}
	if fb.Type.Valid {
		detail.Type = fb.Type.String
	}
	if fb.Severity.Valid {
		detail.Severity = fb.Severity.String
	}
	if fb.TriagedAt.Valid {
		detail.TriagedAt = timestampToString(fb.TriagedAt)
	}
	if detail.HasScreenshot {
		detail.ScreenshotURL = "/api/feedback/" + detail.ID + "/screenshot?sig=" + feedbackScreenshotSig(detail.ID)
	}
	if fb.IssueID.Valid {
		detail.IssueID = uuidToString(fb.IssueID)
		if iss, err := h.Queries.GetIssue(r.Context(), fb.IssueID); err == nil {
			detail.IssueIdentifier = service.IssueIdentifier(h.getIssuePrefix(r.Context(), iss.WorkspaceID), iss.Number)
			if ws, err := h.Queries.GetWorkspace(r.Context(), iss.WorkspaceID); err == nil {
				detail.IssueWorkspaceSlug = ws.Slug
			}
		}
	}
	writeJSON(w, http.StatusOK, detail)
}

// PatchFeedback serves PATCH /api/feedback/{id}.
type patchFeedbackRequest struct {
	Action  string `json:"action"`
	IssueID string `json:"issue_id"`
}

func (h *Handler) PatchFeedback(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	feedbackID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "feedback id")
	if !ok {
		return
	}
	fb, err := h.Queries.GetFeedback(r.Context(), feedbackID)
	if err != nil {
		writeError(w, http.StatusNotFound, "feedback not found")
		return
	}
	if fb.WorkspaceID.Valid {
		if _, ok := h.requireWorkspaceMember(w, r, uuidToString(fb.WorkspaceID), "feedback not found"); !ok {
			return
		}
	} else if uuidToString(fb.UserID) != userID {
		writeError(w, http.StatusNotFound, "feedback not found")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var req patchFeedbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	action := strings.TrimSpace(strings.ToLower(req.Action))

	switch action {
	case "dismiss":
		updated, err := h.Queries.UpdateFeedbackStatus(r.Context(), db.UpdateFeedbackStatusParams{
			ID:     feedbackID,
			Status: "dismissed",
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusConflict, "feedback is not in a triageable state")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to dismiss feedback")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": uuidToString(updated.ID), "status": updated.Status})
	case "mark_triaged":
		updated, err := h.Queries.UpdateFeedbackStatus(r.Context(), db.UpdateFeedbackStatusParams{
			ID:     feedbackID,
			Status: "triaged",
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusConflict, "feedback is not in a triageable state")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to mark feedback triaged")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": uuidToString(updated.ID), "status": updated.Status})
	case "link_issue":
		issueIDStr := strings.TrimSpace(req.IssueID)
		issueUUID, err := uuid.Parse(issueIDStr)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid issue_id")
			return
		}
		iss, err := h.Queries.GetIssue(r.Context(), pgtype.UUID{Bytes: issueUUID, Valid: true})
		if err != nil {
			writeError(w, http.StatusNotFound, "issue not found")
			return
		}
		// Source-workspace membership on the feedback side is already enforced
		// above; additionally the caller must be able to access the issue's
		// workspace, otherwise a source-workspace member could link a report to
		// an arbitrary issue and leak its identifier via GET /api/feedback/{id}.
		if iss.WorkspaceID.Valid {
			if _, ok := h.requireWorkspaceMember(w, r, uuidToString(iss.WorkspaceID), "issue not found"); !ok {
				return
			}
		}
		updated, err := h.Queries.LinkFeedbackIssue(r.Context(), db.LinkFeedbackIssueParams{
			ID:      feedbackID,
			IssueID: pgtype.UUID{Bytes: issueUUID, Valid: true},
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to link issue")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": uuidToString(updated.ID), "issue_id": uuidToString(updated.IssueID)})
	case "file_card":
		// backfill: if already linked, return existing.
		if fb.IssueID.Valid {
			writeJSON(w, http.StatusOK, map[string]any{
				"id":            uuidToString(fb.ID),
				"issue_id":      uuidToString(fb.IssueID),
				"triage_status": "filed",
			})
			return
		}
		// extract report data from the stored row
		message := fb.Message
		reportType := ""
		if fb.Type.Valid {
			reportType = fb.Type.String
		}
		severity := ""
		if fb.Severity.Valid {
			severity = fb.Severity.String
		}
		var metadata map[string]any
		if len(fb.Metadata) > 0 {
			_ = json.Unmarshal(fb.Metadata, &metadata)
		}
		var host *FeedbackHostContext
		var urlStr string
		var clientLogs *FeedbackClientLogs
		host = feedbackHostFromMetadata(fb.Metadata)
		if metadata != nil {
			if v, ok := metadata["url"].(string); ok {
				urlStr = v
			}
			if v, ok := metadata["client_logs"]; ok {
				if b, err := json.Marshal(v); err == nil {
					var cl FeedbackClientLogs
					if err := json.Unmarshal(b, &cl); err == nil {
						clientLogs = &cl
					}
				}
			}
		}
		triage := h.maybeCreateFeedbackTriageCard(r, fb, userID, message, reportType, severity, host, urlStr, clientLogs)
		resp := map[string]any{
			"id":            uuidToString(feedbackID),
			"triage_status": triage.Status,
		}
		if triage.IssueID != "" {
			resp["issue_id"] = triage.IssueID
		}
		if triage.IssueIdentifier != "" {
			resp["issue_identifier"] = triage.IssueIdentifier
		}
		writeJSON(w, http.StatusOK, resp)
	default:
		writeError(w, http.StatusBadRequest, "invalid action: must be dismiss, mark_triaged, link_issue, or file_card")
	}
}

// GetFeedbackTriageSettings exposes workspace.settings.feedback_triage (M-843).
func (h *Handler) GetFeedbackTriageSettings(w http.ResponseWriter, r *http.Request) {
	workspaceID := workspaceIDFromURL(r, "id")
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return
	}
	member, ok := h.requireWorkspaceMember(w, r, workspaceID, "workspace not found")
	if !ok {
		return
	}
	settings, _, _ := h.feedbackTriageSettingsForWorkspace(r.Context(), wsUUID)
	writeJSON(w, http.StatusOK, map[string]any{
		"feedback_triage": settings,
		"editable":        isWorkspaceAdmin(member),
	})
}

// UpdateFeedbackTriageSettings stores workspace.settings.feedback_triage (M-843).
func (h *Handler) UpdateFeedbackTriageSettings(w http.ResponseWriter, r *http.Request) {
	workspaceID := workspaceIDFromURL(r, "id")
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return
	}
	member, ok := h.requireWorkspaceMember(w, r, workspaceID, "workspace not found")
	if !ok {
		return
	}
	if !isWorkspaceAdmin(member) {
		writeError(w, http.StatusForbidden, "only workspace owners and admins can change feedback triage settings")
		return
	}
	var req feedbackTriageSettings
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := h.validateFeedbackTriageSettings(r.Context(), wsUUID, req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := h.setWorkspaceSetting(r, workspaceID, "feedback_triage", req)
	if err != nil {
		slog.Error("update feedback triage settings failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to update feedback triage settings")
		return
	}
	h.publishWorkspaceSettingsChanged(r, updated)
	writeJSON(w, http.StatusOK, map[string]any{"feedback_triage": req, "editable": true})
}

// validateFeedbackTriageSettings checks that a feedback_triage settings object
// is well-formed: project ids must resolve to projects in the target workspace
// (or the source workspace when target_workspace_id is unset). Both the
// dedicated triage-settings endpoint and the generic workspace settings PATCH
// go through this check so neither path can store a routing target that would
// file cards into an unrelated or missing project.
func (h *Handler) validateFeedbackTriageSettings(ctx context.Context, sourceWS pgtype.UUID, settings feedbackTriageSettings) error {
	targetWS := sourceWS
	if v := strings.TrimSpace(settings.TargetWorkspaceID); v != "" {
		u, err := uuid.Parse(v)
		if err != nil {
			return fmt.Errorf("feedback_triage.target_workspace_id must be a valid uuid")
		}
		targetWS = pgtype.UUID{Bytes: u, Valid: true}
	}
	if !targetWS.Valid {
		return fmt.Errorf("feedback_triage.target_workspace_id invalid")
	}
	checkProject := func(id string) error {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		var pu pgtype.UUID
		if err := pu.Scan(id); err != nil || !pu.Valid {
			return fmt.Errorf("feedback_triage project id %q is not a valid uuid", id)
		}
		if _, err := h.Queries.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: pu, WorkspaceID: targetWS}); err != nil {
			return fmt.Errorf("feedback_triage project id %q is not a project in the target workspace", id)
		}
		return nil
	}
	if err := checkProject(settings.DefaultProjectID); err != nil {
		return err
	}
	for _, id := range settings.RoutesByType {
		if err := checkProject(id); err != nil {
			return err
		}
	}
	return nil
}
