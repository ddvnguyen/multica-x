package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestReportDescriptionCarriesSourceMetadataWithoutStoragePath(t *testing.T) {
	metadata, err := json.Marshal(map[string]any{
		"url":     "https://app.example.com/workspaces/moct/issues/M-1",
		"version": "0.14.1",
		"host": map[string]any{
			"host":      "mmx",
			"version":   "0.14.1",
			"workspace": "moct",
			"route":     "/issues",
		},
		"client_logs": map[string]any{
			"errors": []any{map[string]any{"source": "console", "message": "TypeError: x is undefined"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	fb := db.Feedback{
		ID:             pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
		WorkspaceID:    pgtype.UUID{Bytes: [16]byte{2}, Valid: true},
		Message:        "Issue detail crashed on open",
		Metadata:       metadata,
		Type:           pgtype.Text{String: "mmx", Valid: true},
		Severity:       pgtype.Text{String: "high", Valid: true},
		ScreenshotPath: pgtype.Text{String: "feedback/2026-12/secret-key.png", Valid: true},
	}
	description := reportDescription(fb)
	for _, want := range []string{
		"Issue detail crashed on open",
		"- feedback_id: `",
		"- source_workspace: `",
		"- type: `mmx`",
		"- severity: `high`",
		"- url: https://app.example.com/workspaces/moct/issues/M-1",
		"- host: `mmx 0.14.1`",
		"- source workspace (host): `moct`",
		"- route: `/issues`",
	} {
		if !strings.Contains(description, want) {
			t.Fatalf("description missing %q:\n%s", want, description)
		}
	}
	// The storage key is an internal path: the PNG is attached as a file, not
	// linked by its object-store key in the card body.
	if strings.Contains(description, "secret-key.png") || strings.Contains(description, "feedback/2026-12") {
		t.Fatalf("description leaked a storage path:\n%s", description)
	}
}

func TestClientLogsFromMetadata(t *testing.T) {
	if got := clientLogsFromMetadata(nil); got != nil {
		t.Fatalf("empty metadata = %v, want nil", got)
	}
	if got := clientLogsFromMetadata([]byte(`{"other":1}`)); got != nil {
		t.Fatalf("metadata without client_logs = %v, want nil", got)
	}
	raw := []byte(`{"client_logs":{"errors":[{"at":1,"source":"console","message":"boom"}],"api":[{"method":"GET","path":"/api/issues","status":500}]}}`)
	logs := clientLogsFromMetadata(raw)
	if logs == nil || len(logs.Errors) != 1 || logs.Errors[0].Message != "boom" || len(logs.API) != 1 || logs.API[0].Status == nil || *logs.API[0].Status != 500 {
		t.Fatalf("clientLogsFromMetadata = %+v, want the full capped buffer", logs)
	}
}

func TestAttachReportEvidenceWithoutStorageIsNoop(t *testing.T) {
	// Best effort: a misconfigured storage must never fail a backfill or panic.
	attachReportEvidence(context.Background(), nil, nil, pgtype.UUID{}, pgtype.UUID{}, db.Feedback{
		Metadata:       []byte(`{"client_logs":{"errors":[{"message":"boom"}]}}`),
		ScreenshotPath: pgtype.Text{String: "feedback/2026-12/shot.png", Valid: true},
	}, pgtype.UUID{})
}
