// backfill_insights_issues files the reports that predate MMX's Insights
// integration as labeled issues in the configured Insights workspace/project.
//
// It is a one-off operator command, deliberately separate from migrations and
// startup: a large feedback table must never block a deploy. It is idempotent
// — only rows whose issue_id is still NULL are candidates, and each row is
// linked to its new issue in the same pass — so an interrupted run resumes by
// simply being run again.
//
// Required environment:
//
//	DATABASE_URL                 connection string for the Multica database
//	MMX_INSIGHTS_WORKSPACE_ID    UUID of the Insights workspace
//	MMX_INSIGHTS_PROJECT_ID      UUID of the triage project in that workspace
//
// With --dry-run the command only reports how many rows it would file.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/storage"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const advisoryLockName = "insights_issue_backfill"

func main() {
	logger.Init()
	if err := run(); err != nil {
		slog.Error("insights issue backfill failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	dryRun := flag.Bool("dry-run", false, "report candidate count without writing")
	limit := flag.Int("limit", 0, "file at most N reports (0 = all)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	wsStr := strings.TrimSpace(os.Getenv("MMX_INSIGHTS_WORKSPACE_ID"))
	projStr := strings.TrimSpace(os.Getenv("MMX_INSIGHTS_PROJECT_ID"))
	if wsStr == "" || projStr == "" {
		return fmt.Errorf("MMX_INSIGHTS_WORKSPACE_ID and MMX_INSIGHTS_PROJECT_ID are required")
	}
	wsID, err := util.ParseUUID(wsStr)
	if err != nil {
		return fmt.Errorf("parse MMX_INSIGHTS_WORKSPACE_ID: %w", err)
	}
	projID, err := util.ParseUUID(projStr)
	if err != nil {
		return fmt.Errorf("parse MMX_INSIGHTS_PROJECT_ID: %w", err)
	}

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}

	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire advisory-lock connection: %w", err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, advisoryLockName); err != nil {
		return fmt.Errorf("acquire advisory lock: %w", err)
	}
	defer func() {
		_, _ = lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, advisoryLockName)
	}()

	var store storage.Storage
	s3 := storage.NewS3StorageFromEnv()
	if s3 != nil {
		store = s3
	} else {
		local := storage.NewLocalStorageFromEnv()
		if local != nil {
			store = local
		}
	}

	q := db.New(pool)
	_, err = q.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: projID, WorkspaceID: wsID})
	if err != nil {
		return fmt.Errorf("insights project %s is not in workspace %s: %w", projID, wsID, err)
	}
	cardStatus := "todo"
	if def, _, err := issueworkflow.ForProject(ctx, q, wsID, projID); err == nil && def != nil && def.Has("triage") {
		cardStatus = "triage"
	}

	query := `SELECT id FROM feedback WHERE issue_id IS NULL AND type IS NOT NULL ORDER BY created_at ASC`
	args := []any{}
	if *limit > 0 {
		query += ` LIMIT $1`
		args = append(args, *limit)
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("list unlinked reports: %w", err)
	}
	var ids []pgtype.UUID
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan report id: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate report ids: %w", err)
	}

	slog.Info("insights issue backfill started", "candidates", len(ids), "dry_run", *dryRun)
	if *dryRun {
		return nil
	}

	issueSvc := service.NewIssueService(q, pool, nil, analytics.NoopClient{}, nil)
	var filed, failed int
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		fb, err := q.GetFeedback(ctx, id)
		if err != nil {
			slog.Warn("load report failed", "id", uuidToString(id), "error", err)
			failed++
			continue
		}
		// The advisory lock above serializes operators; re-check the row's
		// link state in case an earlier pass filed it after our candidate list.
		if fb.IssueID.Valid {
			continue
		}
		labelIDs := resolveLabels(ctx, q, wsID, fb.Type.String, fb.Severity.String)
		// Backfill never assigns or enqueues (avoid TaskService dependency).
		var assigneeID pgtype.UUID
		var assigneeType pgtype.Text
		res, err := issueSvc.Create(ctx, service.IssueCreateParams{
			WorkspaceID:  wsID,
			Title:        reportTitle(fb.Message),
			Description:  pgtype.Text{String: reportDescription(fb), Valid: true},
			Status:       cardStatus,
			Priority:     "none",
			CreatorType:  "member",
			CreatorID:    fb.UserID,
			ProjectID:    projID,
			LabelIDs:     labelIDs,
			AssigneeID:   assigneeID,
			AssigneeType: assigneeType,
		}, service.IssueCreateOpts{})
		if err != nil {
			slog.Warn("create insights issue failed", "report", uuidToString(id), "error", err)
			failed++
			continue
		}
		if _, err := q.LinkFeedbackIssue(ctx, db.LinkFeedbackIssueParams{ID: id, IssueID: res.Issue.ID}); err != nil {
			slog.Warn("link report to insights issue failed", "report", uuidToString(id), "error", err)
			failed++
			continue
		}
		attachReportEvidence(ctx, store, q, wsID, res.Issue.ID, fb, id)
		filed++
	}
	// Second pass: attach evidence to already-linked cards whose screenshots
	// were lost (old sweeper) — idempotent by filename.
	linkedRows, _ := pool.Query(ctx, `SELECT id FROM feedback WHERE issue_id IS NOT NULL AND type IS NOT NULL`)
	var linkedIDs []pgtype.UUID
	for linkedRows.Next() {
		var lid pgtype.UUID
		if err := linkedRows.Scan(&lid); err == nil {
			linkedIDs = append(linkedIDs, lid)
		}
	}
	linkedRows.Close()
	for _, lid := range linkedIDs {
		fb, err := q.GetFeedback(ctx, lid)
		if err != nil || !fb.IssueID.Valid {
			continue
		}
		// skip if screenshot already attached
		atts, _ := q.ListAttachmentsByIssue(ctx, db.ListAttachmentsByIssueParams{IssueID: fb.IssueID, WorkspaceID: wsID})
		hasShot := false
		for _, a := range atts {
			if a.Filename == "screenshot.png" {
				hasShot = true
			}
		}
		if hasShot {
			continue
		}
		attachReportEvidence(ctx, store, q, wsID, fb.IssueID, fb, lid)
	}

	slog.Info("insights issue backfill finished", "filed", filed, "failed", failed)
	if failed > 0 {
		return fmt.Errorf("%d reports could not be filed; rerun is safe", failed)
	}
	return nil
}

func resolveLabels(ctx context.Context, q *db.Queries, wsID pgtype.UUID, reportType, severity string) []pgtype.UUID {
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
	labels, err := q.ListLabels(ctx, db.ListLabelsParams{WorkspaceID: wsID, ResourceType: "issue"})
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
		created, err := q.CreateLabel(ctx, db.CreateLabelParams{
			WorkspaceID:  wsID,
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

func reportTitle(message string) string {
	first := message
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimSpace(first)
	const maxTitleRunes = 120
	if runes := []rune(first); len(runes) > maxTitleRunes {
		first = string(runes[:maxTitleRunes]) + "…"
	}
	if first == "" {
		return "Issue report"
	}
	return first
}

func reportDescription(fb db.Feedback) string {
	var b strings.Builder
	b.WriteString(fb.Message)
	b.WriteString("\n\n### Report context\n")
	for _, line := range [][2]string{
		{"feedback_id", uuidToString(fb.ID)},
		{"source_workspace", uuidToString(fb.WorkspaceID)},
		{"type", fb.Type.String},
		{"severity", fb.Severity.String},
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
		}
		if meta.Version != "" {
			b.WriteString("- version: `" + meta.Version + "`\n")
		}
		if meta.Host.Workspace != "" {
			b.WriteString("- source workspace (host): `" + meta.Host.Workspace + "`\n")
		}
		if meta.Host.Route != "" {
			b.WriteString("- route: `" + meta.Host.Route + "`\n")
		}
	}
	return b.String()
}

func uuidToString(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	return uuid.UUID(id.Bytes).String()
}

func attachReportEvidence(ctx context.Context, store storage.Storage, q *db.Queries, wsID, issueID pgtype.UUID, fb db.Feedback, reportID pgtype.UUID) {
	var png []byte
	if fb.ScreenshotPath.Valid && fb.ScreenshotPath.String != "" && store != nil {
		if rc, err := store.GetReader(ctx, fb.ScreenshotPath.String); err == nil {
			data, _ := io.ReadAll(rc)
			rc.Close()
			png = data
		}
	}
	handler.AttachInsightsFiles(ctx, store, q, wsID, issueID, uuidToString(fb.UserID), png, clientLogsFromMetadata(fb.Metadata))
}

// clientLogsFromMetadata decodes the full (32 KiB-capped) client-log buffer
// stored under feedback.metadata.client_logs. It is shared with the live hook's
// evidence path so a backfilled card carries the same evidence as a new one.
func clientLogsFromMetadata(raw []byte) *handler.FeedbackClientLogs {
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
	var logs handler.FeedbackClientLogs
	if err := json.Unmarshal(encoded, &logs); err != nil {
		return nil
	}
	return &logs
}
