package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/logger"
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

// --- MMX fork logic moved from feedback.go (M-1316) ---

// MMX constants for report-issue tracer / multipart upload.
const (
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

// FeedbackClientLogs is the capped prod ring-buffer the report modal attaches.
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

func (h *Handler) parseFeedbackMultipart(w http.ResponseWriter, r *http.Request) (CreateFeedbackRequest, []byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, feedbackMultipartLimit)
	if err := r.ParseMultipartForm(feedbackMultipartLimit); err != nil {
		writeError(w, http.StatusBadRequest, "invalid multipart form")
		return CreateFeedbackRequest{}, nil, false
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	var req CreateFeedbackRequest
	if raw := r.FormValue("report"); raw == "" {
		writeError(w, http.StatusBadRequest, "missing report field")
		return CreateFeedbackRequest{}, nil, false
	} else if err := json.Unmarshal([]byte(raw), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid report JSON")
		return CreateFeedbackRequest{}, nil, false
	}

	var png []byte
	if files := r.MultipartForm.File["screenshot"]; len(files) > 0 {
		fh := files[0]
		if fh.Size > feedbackScreenshotMaxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "screenshot too large")
			return CreateFeedbackRequest{}, nil, false
		}
		f, err := fh.Open()
		if err != nil {
			writeError(w, http.StatusBadRequest, "failed to read screenshot")
			return CreateFeedbackRequest{}, nil, false
		}
		defer f.Close()
		buf, err := io.ReadAll(io.LimitReader(f, feedbackScreenshotMaxBytes+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "failed to read screenshot")
			return CreateFeedbackRequest{}, nil, false
		}
		if int64(len(buf)) > feedbackScreenshotMaxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "screenshot too large")
			return CreateFeedbackRequest{}, nil, false
		}
		if !isPNGMagic(buf) {
			writeError(w, http.StatusBadRequest, "screenshot must be a PNG")
			return CreateFeedbackRequest{}, nil, false
		}
		png = buf
	}
	return req, png, true
}

func isPNGMagic(buf []byte) bool {
	return len(buf) >= 8 &&
		buf[0] == 0x89 && buf[1] == 0x50 && buf[2] == 0x4E && buf[3] == 0x47 &&
		buf[4] == 0x0D && buf[5] == 0x0A && buf[6] == 0x1A && buf[7] == 0x0A
}

// normalizeFeedbackForkFields validates the fork-only report fields (type,
// severity) and normalizes the host context. Returns ok=false after writing
// an error response on validation failure.
func (h *Handler) normalizeFeedbackForkFields(w http.ResponseWriter, req CreateFeedbackRequest) (string, string, *FeedbackHostContext, bool) {
	reportType, ok := normalizeOptionalEnum(derefFeedbackString(req.Type), validFeedbackTypes)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid type: must be one of mmx, workflow, mcp, other")
		return "", "", nil, false
	}
	severity, ok := normalizeOptionalEnum(derefFeedbackString(req.Severity), validFeedbackSeverities)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid severity: must be one of low, medium, high, critical")
		return "", "", nil, false
	}
	host := normalizeFeedbackHost(req.Host)
	return reportType, severity, host, true
}

// augmentFeedbackMetadata adds fork-only host and (trimmed) client-log data.
func (h *Handler) augmentFeedbackMetadata(r *http.Request, metadata map[string]any, req CreateFeedbackRequest, host *FeedbackHostContext) {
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
}

// insertFeedbackWithScreenshot uploads the screenshot and creates the feedback
// row via the screenshot-aware query. Returns the created row or writes an
// error response and returns a non-nil error on failure.
func (h *Handler) insertFeedbackWithScreenshot(w http.ResponseWriter, r *http.Request, userID, message string, metaBytes []byte, workspaceID pgtype.UUID, reportType, severity string, png []byte) (db.Feedback, error) {
	if h.Storage == nil {
		slog.Warn("feedback screenshot rejected: storage not configured", logger.RequestAttrs(r)...)
		writeError(w, http.StatusBadGateway, "screenshot storage not configured")
		return db.Feedback{}, fmt.Errorf("storage not configured")
	}
	now := time.Now().UTC()
	screenshotKey := fmt.Sprintf("feedback/%04d-%02d/%s.png", now.Year(), int(now.Month()), uuid.NewString())
	if _, err := h.Storage.Upload(r.Context(), screenshotKey, png, "image/png", "screenshot.png"); err != nil {
		slog.Warn("feedback screenshot upload failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusBadGateway, "failed to store screenshot")
		return db.Feedback{}, err
	}

	purgeAfter := pgtype.Timestamptz{Time: time.Now().UTC().AddDate(0, 0, feedbackScreenshotRetentionDays), Valid: true}
	fb, err := h.Queries.CreateFeedbackWithScreenshot(r.Context(), db.CreateFeedbackWithScreenshotParams{
		UserID:         parseUUID(userID),
		Message:        message,
		Metadata:       metaBytes,
		WorkspaceID:    workspaceID,
		Type:           pgtype.Text{String: reportType, Valid: reportType != ""},
		Severity:       pgtype.Text{String: severity, Valid: severity != ""},
		ScreenshotPath: pgtype.Text{String: screenshotKey, Valid: true},
		PurgeAfter:     purgeAfter,
	})
	if err != nil {
		slog.Warn("store feedback report failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to store feedback")
		return db.Feedback{}, err
	}
	return fb, nil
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
