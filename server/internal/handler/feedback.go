package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/logger"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/middleware"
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
	// feedbackScreenshotRetentionDays is the default purge_after window on the
	// upstream feedback row. The screenshot itself is a durable issue
	// attachment now; the retention sweeper is gone.
	feedbackScreenshotRetentionDays = 60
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
		trimmed := *req.ClientLogs
		for {
			b, err := json.Marshal(trimmed)
			if err != nil {
				break
			}
			if len(b) <= feedbackClientLogsMaxChars {
				break
			}
			if len(trimmed.Errors) > 0 && len(trimmed.Errors) >= len(trimmed.API) {
				trimmed.Errors = trimmed.Errors[:len(trimmed.Errors)-1]
			} else if len(trimmed.API) > 0 {
				trimmed.API = trimmed.API[:len(trimmed.API)-1]
			} else {
				break
			}
		}
		if logsJSON, err := json.Marshal(trimmed); err == nil {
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

	if err != nil {
		slog.Warn("store feedback report failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to store feedback")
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
	// must not fail the submission — the response reports it instead.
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

// feedbackTriageDescription builds the card body: the reporter's message, the
// structured context block a triager needs to reproduce the report, the
// screenshot when one was stored, and a bounded client-log excerpt. The
// feedback row keeps the full (32 KiB-capped) logs in metadata; the card is a
// pointer, not the archive. Shared by the live hook and the backfill so both
// produce identical cards.
func FeedbackTriageDescription(fb db.Feedback, message, reportType, severity string) string {
	feedbackID := uuidToString(fb.ID)
	var b strings.Builder
	b.WriteString(message)

	b.WriteString("\n\n### Report context\n")
	for _, line := range [][2]string{
		{"feedback_id", feedbackID},
		{"source_workspace", uuidToString(fb.WorkspaceID)},
		{"type", reportType},
		{"severity", severity},
	} {
		if line[1] != "" {
			b.WriteString("- " + line[0] + ": `" + line[1] + "`\n")
		}
	}

	var meta struct {
		URL     string `json:"url"`
		Version string `json:"version"`
		Host    struct {
			Host      string `json:"host"`
			Version   string `json:"version"`
			Workspace string `json:"workspace"`
			Route     string `json:"route"`
			Viewport  string `json:"viewport"`
			Theme     string `json:"theme"`
		} `json:"host"`
	}
	if err := json.Unmarshal(fb.Metadata, &meta); err == nil {
		if meta.URL != "" {
			b.WriteString("- url: " + meta.URL + "\n")
		}
		if meta.Host.Host != "" {
			v := meta.Host.Host
			if meta.Host.Version != "" {
				v += " " + meta.Host.Version
			}
			b.WriteString("- host: `" + v + "`\n")
			if meta.Host.Route != "" {
				b.WriteString("- route: `" + meta.Host.Route + "`\n")
			}
			if meta.Host.Viewport != "" {
				b.WriteString("- viewport: `" + meta.Host.Viewport + "`\n")
			}
			if meta.Host.Theme != "" {
				b.WriteString("- theme: `" + meta.Host.Theme + "`\n")
			}
			if meta.Host.Workspace != "" {
				b.WriteString("- source workspace (host): `" + meta.Host.Workspace + "`\n")
			}
		}
		if meta.Version != "" {
			b.WriteString("- version: `" + meta.Version + "`\n")
		}
	}

	if fb.ScreenshotPath.Valid && fb.ScreenshotPath.String != "" {
		b.WriteString("- screenshot: attached to this issue\n")
	}

	// client logs excerpt from metadata
	if logs := clientLogsFromMetadata(fb.Metadata); logs != nil {
		if excerpt, summary := feedbackTriageClientLogsExcerpt(logs); excerpt != "" {
			b.WriteString("\n<details><summary>Client logs (" + summary + ")</summary>\n\n")
			b.WriteString("```json\n" + excerpt + "\n```\n\n</details>\n")
		}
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

// clientLogsFromMetadata decodes the full (32 KiB-capped) client-log buffer
// stored under feedback.metadata.client_logs.
func clientLogsFromMetadata(raw []byte) *FeedbackClientLogs {
	if len(raw) == 0 {
		return nil
	}
	var metadata map[string]any
	if err := json.Unmarshal(raw, &metadata); err != nil || metadata == nil {
		return nil
	}
	v, ok := metadata["client_logs"]
	if !ok {
		return nil
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var logs FeedbackClientLogs
	if err := json.Unmarshal(encoded, &logs); err != nil {
		return nil
	}
	return &logs
}
