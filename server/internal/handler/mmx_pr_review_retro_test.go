package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestWebhook_PRReview_RetroAdjustment(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	ctx := context.Background()
	secret := "pr-review-retro-secret"
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)

	const installationID int64 = 88776655
	created := prAutoCompleteTestIssue(t, "PR review retro test issue", installationID)
	issueID := created.ID

	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 60, "model_quality": "60"})
	t.Cleanup(func() {
		bg := context.Background()
		testPool.Exec(bg, `DELETE FROM mmx_retro_event WHERE issue_id = $1`, issueID)
		testPool.Exec(bg, `DELETE FROM mmx_run_score WHERE issue_id = $1`, issueID)
	})

	readRetro := func() int {
		t.Helper()
		var v int
		row := testPool.QueryRow(ctx, `SELECT retro_adjustment FROM mmx_run_score WHERE issue_id = $1::uuid ORDER BY created_at DESC LIMIT 1`, issueID)
		if err := row.Scan(&v); err != nil {
			t.Fatalf("read retro_adjustment: %v", err)
		}
		return v
	}

	fireReview := func(reviewID int64, state string) {
		t.Helper()
		payload := map[string]any{
			"action":       state,
			"review":       map[string]any{"id": reviewID, "state": state},
			"pull_request": map[string]any{"number": 1},
			"repository":   map[string]any{"name": "widget", "owner": map[string]any{"login": "race-link-org"}},
			"installation": map[string]any{"id": installationID},
		}
		raw, _ := json.Marshal(payload)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(raw)
		sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		req := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(raw))
		req.Header.Set("X-GitHub-Event", "pull_request_review")
		req.Header.Set("X-Hub-Signature-256", sig)
		testutil.Call(t, testHandler.HandleGitHubWebhook, req).Want(http.StatusAccepted)
	}

	// Link a PR to the issue first via a pull_request webhook.
	prPayload := map[string]any{
		"action": "opened",
		"pull_request": map[string]any{
			"number": 1, "html_url": "https://github.com/race-link-org/widget/pull/1",
			"title": "Fix " + created.Identifier, "body": "", "state": "open",
			"draft": false, "merged": false,
			"created_at": "2026-04-28T00:00:00Z", "updated_at": "2026-04-28T00:00:00Z",
			"head": map[string]any{"ref": "x"}, "user": map[string]any{"login": "u"},
		},
		"repository":   map[string]any{"name": "widget", "owner": map[string]any{"login": "race-link-org"}},
		"installation": map[string]any{"id": installationID},
	}
	prRaw, _ := json.Marshal(prPayload)
	prMac := hmac.New(sha256.New, []byte(secret))
	prMac.Write(prRaw)
	prSig := "sha256=" + hex.EncodeToString(prMac.Sum(nil))
	prReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(prRaw))
	prReq.Header.Set("X-GitHub-Event", "pull_request")
	prReq.Header.Set("X-Hub-Signature-256", prSig)
	testutil.Call(t, testHandler.HandleGitHubWebhook, prReq).Want(http.StatusAccepted)

	// approved -> +5
	fireReview(1001, "approved")
	if got := readRetro(); got != 5 {
		t.Fatalf("after approved: retro_adjustment=%d, want 5", got)
	}
	// redelivery -> no double count
	fireReview(1001, "approved")
	if got := readRetro(); got != 5 {
		t.Fatalf("after redelivery: retro_adjustment=%d, want 5", got)
	}
	// changes_requested -> total -7 (5 - 12)
	fireReview(1002, "changes_requested")
	if got := readRetro(); got != -7 {
		t.Fatalf("after changes_requested: retro_adjustment=%d, want -7", got)
	}
	// commented / dismissed -> no change
	fireReview(1003, "commented")
	fireReview(1004, "dismissed")
	if got := readRetro(); got != -7 {
		t.Fatalf("after commented/dismissed: retro_adjustment=%d, want -7", got)
	}

	// flag off -> no change
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, false)
	fireReview(1005, "approved")
	if got := readRetro(); got != -7 {
		t.Fatalf("flag off: retro_adjustment=%d, want -7", got)
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	_ = fmt.Sprintf
}
