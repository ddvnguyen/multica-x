package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestCreateFeedbackHappyPath(t *testing.T) {
	clearFeedbackForTestUser(t)

	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message: "Love the product, dark mode flashes on startup",
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ID == "" {
		t.Fatal("expected feedback id in response")
	}
}

func TestCreateFeedbackStoresStructuredContext(t *testing.T) {
	clearFeedbackForTestUser(t)

	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message: "Desktop route crashed",
		Context: &FeedbackContext{
			Kind:    "desktop_route_error",
			Trigger: "route-errorElement",
			Error: FeedbackErrorContext{
				Name:    "TypeError",
				Message: "Cannot read properties of undefined",
				Stack:   "TypeError: Cannot read properties of undefined",
			},
		},
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	var metadata []byte
	if err := testPool.QueryRow(
		context.Background(),
		`SELECT metadata FROM feedback WHERE id = $1`,
		parseUUID(resp.ID),
	).Scan(&metadata); err != nil {
		t.Fatalf("load feedback metadata: %v", err)
	}
	var stored struct {
		Context *FeedbackContext `json:"context"`
	}
	if err := json.Unmarshal(metadata, &stored); err != nil {
		t.Fatalf("decode feedback metadata: %v", err)
	}
	if stored.Context == nil {
		t.Fatal("expected structured context in feedback metadata")
	}
	if stored.Context.Kind != "desktop_route_error" {
		t.Fatalf("context kind = %q, want desktop_route_error", stored.Context.Kind)
	}
	if stored.Context.Trigger != "route-errorElement" {
		t.Fatalf("context trigger = %q, want route-errorElement", stored.Context.Trigger)
	}
	if stored.Context.Error.Name != "TypeError" {
		t.Fatalf("error name = %q, want TypeError", stored.Context.Error.Name)
	}
	if stored.Context.Error.Message != "Cannot read properties of undefined" {
		t.Fatalf(
			"error message = %q, want Cannot read properties of undefined",
			stored.Context.Error.Message,
		)
	}
	if stored.Context.Error.Stack != "TypeError: Cannot read properties of undefined" {
		t.Fatalf(
			"error stack = %q, want TypeError: Cannot read properties of undefined",
			stored.Context.Error.Stack,
		)
	}
}

func TestCreateFeedbackRejectsMalformedContext(t *testing.T) {
	req := newRequest("POST", "/api/feedback", map[string]any{
		"message": "Desktop route crashed",
		"context": "not-an-object",
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCreateFeedbackRejectsUnknownContextKind(t *testing.T) {
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message: "Desktop route crashed",
		Context: &FeedbackContext{
			Kind:    "arbitrary_diagnostic",
			Trigger: "route-errorElement",
			Error: FeedbackErrorContext{
				Name:    "TypeError",
				Message: "Cannot read properties of undefined",
			},
		},
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCreateFeedbackRejectsEmptyContextFields(t *testing.T) {
	tests := []struct {
		name    string
		context FeedbackContext
	}{
		{
			name:    "empty context",
			context: FeedbackContext{},
		},
		{
			name: "trigger",
			context: FeedbackContext{
				Kind: desktopRouteErrorFeedbackContextKind,
				Error: FeedbackErrorContext{
					Name:    "TypeError",
					Message: "Cannot read properties of undefined",
				},
			},
		},
		{
			name: "error name",
			context: FeedbackContext{
				Kind:    desktopRouteErrorFeedbackContextKind,
				Trigger: "route-errorElement",
				Error: FeedbackErrorContext{
					Name:    "   ",
					Message: "Cannot read properties of undefined",
				},
			},
		},
		{
			name: "error message",
			context: FeedbackContext{
				Kind:    desktopRouteErrorFeedbackContextKind,
				Trigger: "route-errorElement",
				Error: FeedbackErrorContext{
					Name:    "TypeError",
					Message: "\n\t",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
				Message: "Desktop route crashed",
				Context: &tt.context,
			})
			w := httptest.NewRecorder()
			testHandler.CreateFeedback(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestCreateFeedbackEmptyMessage(t *testing.T) {
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{Message: "   "})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCreateFeedbackRateLimit(t *testing.T) {
	clearFeedbackForTestUser(t)

	for i := 0; i < feedbackHourlyRateLimit; i++ {
		req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
			Message: "feedback #" + strconv.Itoa(i),
		})
		w := httptest.NewRecorder()
		testHandler.CreateFeedback(w, req)
		if w.Code != http.StatusCreated {
			t.Fatalf("iteration %d: expected 201, got %d: %s", i, w.Code, w.Body.String())
		}
	}
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{Message: "one too many"})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d: %s", w.Code, w.Body.String())
	}
}

// clearFeedbackForTestUser wipes all feedback rows for the shared test user
// at both test start (fresh state) and test end (via t.Cleanup), so tests
// in this file don't interfere with each other or with the hourly rate-limit
// window when run in sequence.
func clearFeedbackForTestUser(t *testing.T) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), `DELETE FROM feedback WHERE user_id = $1`, parseUUID(testUserID)); err != nil {
		t.Fatalf("clear feedback: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM feedback WHERE user_id = $1`, parseUUID(testUserID))
	})
}

func TestCreateFeedbackStoresReportFields(t *testing.T) {
	clearFeedbackForTestUser(t)

	reportType := "mmx"
	severity := "high"
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message:  "Island crashed on open",
		Type:     &reportType,
		Severity: &severity,
		Host:     &FeedbackHostContext{Host: "dsh", Version: "0.14.1", Route: "/w/1/issues"},
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	var storedType, storedSeverity string
	var metadata []byte
	if err := testPool.QueryRow(
		context.Background(),
		`SELECT type, severity, metadata FROM feedback WHERE id = $1`,
		parseUUID(resp.ID),
	).Scan(&storedType, &storedSeverity, &metadata); err != nil {
		t.Fatalf("load feedback row: %v", err)
	}
	if storedType != "mmx" {
		t.Fatalf("type = %q, want mmx", storedType)
	}
	if storedSeverity != "high" {
		t.Fatalf("severity = %q, want high", storedSeverity)
	}
	var meta struct {
		Host *FeedbackHostContext `json:"host"`
	}
	if err := json.Unmarshal(metadata, &meta); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if meta.Host == nil || meta.Host.Host != "dsh" {
		t.Fatalf("host = %+v, want dsh", meta.Host)
	}
	if meta.Host.Route != "/w/1/issues" {
		t.Fatalf("route = %q, want /w/1/issues", meta.Host.Route)
	}
}

func TestCreateFeedbackRejectsBadTypeAndSeverity(t *testing.T) {
	reportType := "nonsense"
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message: "bad type",
		Type:    &reportType,
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad type: expected 400, got %d", w.Code)
	}

	good := "mmx"
	badSev := "p0"
	req = newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message:  "bad severity",
		Type:     &good,
		Severity: &badSev,
	})
	w = httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad severity: expected 400, got %d", w.Code)
	}
}

func TestCreateFeedbackBlankHostDropped(t *testing.T) {
	clearFeedbackForTestUser(t)

	reportType := "workflow"
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message: "no host value",
		Type:    &reportType,
		Host:    &FeedbackHostContext{},
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var metadata []byte
	if err := testPool.QueryRow(
		context.Background(),
		`SELECT metadata FROM feedback WHERE id = $1`,
		parseUUID(resp.ID),
	).Scan(&metadata); err != nil {
		t.Fatalf("load feedback metadata: %v", err)
	}
	if strings.Contains(string(metadata), `"host"`) {
		t.Fatalf("expected no host key in metadata, got %s", metadata)
	}
}

func TestFeedbackTriageStatusFallsBackToTodoWithoutWorkflow(t *testing.T) {
	if got := testHandler.feedbackTriageStatus(context.Background(), parseUUID(testWorkspaceID), pgtype.UUID{}); got != "todo" {
		t.Fatalf("status = %q, want todo", got)
	}
}

func TestCreateFeedbackTriageCardLinkedWhenConfigured(t *testing.T) {
	clearFeedbackForTestUser(t)

	// Feedback project on the implicit Default workflow: no `triage` step, so
	// the card files in todo. Exercises the full store → card → back-link path.
	var projectID string
	if err := testPool.QueryRow(
		context.Background(),
		`INSERT INTO project (workspace_id, title) VALUES ($1, 'Feedback') RETURNING id`,
		parseUUID(testWorkspaceID),
	).Scan(&projectID); err != nil {
		t.Fatalf("create feedback project: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE project_id = $1::uuid`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM project WHERE id = $1::uuid`, projectID)
	})

	t.Setenv("FEEDBACK_TRIAGE_PROJECT_ID", projectID)

	reportType := "mcp"
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message:     "MCP tool dropped the payload\nsecond line",
		Type:        &reportType,
		WorkspaceID: &testWorkspaceID,
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var issueID pgtype.UUID
	if err := testPool.QueryRow(
		context.Background(),
		`SELECT issue_id FROM feedback WHERE id = $1`,
		parseUUID(resp.ID),
	).Scan(&issueID); err != nil {
		t.Fatalf("load feedback link: %v", err)
	}
	if !issueID.Valid {
		t.Fatal("expected feedback row linked to a triage card")
	}
	var cardStatus, cardProject, cardTitle string
	if err := testPool.QueryRow(
		context.Background(),
		`SELECT status, project_id, title FROM issue WHERE id = $1`,
		issueID,
	).Scan(&cardStatus, &cardProject, &cardTitle); err != nil {
		t.Fatalf("load triage card: %v", err)
	}
	if cardStatus != "todo" {
		t.Fatalf("card status = %q, want todo (Default workflow has no triage step)", cardStatus)
	}
	if cardProject != projectID {
		t.Fatalf("card project = %q, want %q", cardProject, projectID)
	}
	if cardTitle != "MCP tool dropped the payload" {
		t.Fatalf("card title = %q, want first line of report", cardTitle)
	}
	if resp.TriageStatus != feedbackTriageFiled {
		t.Fatalf("triage_status = %q, want filed", resp.TriageStatus)
	}
	if resp.IssueID == nil || *resp.IssueID != uuidToString(issueID) {
		t.Fatalf("response issue_id = %v, want %q", resp.IssueID, uuidToString(issueID))
	}
	if resp.IssueIdentifier == nil || !strings.Contains(*resp.IssueIdentifier, "-") {
		t.Fatalf("response issue_identifier = %v, want a prefixed identifier", resp.IssueIdentifier)
	}
}

// TestCreateFeedbackTriageCardCarriesEvidence covers the enriched card body
// (M-827 step 3): the triager must see the report context, the screenshot link
// and a bounded client-log excerpt on the card itself, not just the raw
// message. The full log buffer stays in feedback.metadata.
func TestCreateFeedbackTriageCardCarriesEvidence(t *testing.T) {
	clearFeedbackForTestUser(t)
	useFeedbackTestStorage(t)

	var projectID string
	if err := testPool.QueryRow(context.Background(),
		`INSERT INTO project (workspace_id, title) VALUES ($1, 'Feedback') RETURNING id`,
		parseUUID(testWorkspaceID),
	).Scan(&projectID); err != nil {
		t.Fatalf("create feedback project: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE project_id = $1::uuid`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM project WHERE id = $1::uuid`, projectID)
	})
	t.Setenv("FEEDBACK_TRIAGE_PROJECT_ID", projectID)

	report := `{
		"message": "Issue detail crashed on open",
		"type": "mmx",
		"severity": "high",
		"workspace_id": "` + testWorkspaceID + `",
		"url": "https://app.example.com/workspaces/moct/issues/M-1",
		"host": {"host": "mmx", "version": "0.14.1", "route": "/issues", "viewport": "1440x900", "theme": "dark"},
		"client_logs": {
			"errors": [{"at": 1, "source": "console", "message": "TypeError: x is undefined"}],
			"api": [{"method": "GET", "path": "/api/issues/M-1", "status": 500, "duration_ms": 12}]
		}
	}`
	req := feedbackMultipartRequest(t, report, testPNG, "shot.png")
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.TriageStatus != feedbackTriageFiled || resp.IssueIdentifier == nil {
		t.Fatalf("triage = %q / %v, want filed with an identifier", resp.TriageStatus, resp.IssueIdentifier)
	}

	var description string
	if err := testPool.QueryRow(context.Background(),
		`SELECT description FROM issue WHERE id = $1`, parseUUID(*resp.IssueID),
	).Scan(&description); err != nil {
		t.Fatalf("load card description: %v", err)
	}
	for _, want := range []string{
		"Issue detail crashed on open",
		"### Report context",
		"- feedback_id: `" + resp.ID + "`",
		"- type: `mmx`",
		"- severity: `high`",
		"- host: `mmx 0.14.1`",
		"- route: `/issues`",
		"- viewport: `1440x900`",
		"- theme: `dark`",
		"- url: https://app.example.com/workspaces/moct/issues/M-1",
		"![Report screenshot](/api/feedback/" + resp.ID + "/screenshot?sig=",
		"<details><summary>Client logs (1 errors, 1 API calls)</summary>",
		"TypeError: x is undefined",
		"/api/issues/M-1",
	} {
		if !strings.Contains(description, want) {
			t.Fatalf("card description missing %q:\n%s", want, description)
		}
	}
	// The image must carry the capability sig, otherwise a card rendered in
	// another workspace cannot load it.
	signedImage := "![Report screenshot](/api/feedback/" + resp.ID + "/screenshot?sig=" + feedbackScreenshotSig(resp.ID) + ")"
	if !strings.Contains(description, signedImage) {
		t.Fatalf("card description missing signed screenshot URL %q:\n%s", signedImage, description)
	}
}

// TestCreateFeedbackTriageCardWithoutScreenshotOmitsImage keeps the image line
// off cards whose report had no attachment: a broken image renders as noise.
func TestCreateFeedbackTriageCardWithoutScreenshotOmitsImage(t *testing.T) {
	clearFeedbackForTestUser(t)

	var projectID string
	if err := testPool.QueryRow(context.Background(),
		`INSERT INTO project (workspace_id, title) VALUES ($1, 'Feedback') RETURNING id`,
		parseUUID(testWorkspaceID),
	).Scan(&projectID); err != nil {
		t.Fatalf("create feedback project: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE project_id = $1::uuid`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM project WHERE id = $1::uuid`, projectID)
	})
	t.Setenv("FEEDBACK_TRIAGE_PROJECT_ID", projectID)

	reportType := "mcp"
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message:     "no shot here",
		Type:        &reportType,
		WorkspaceID: &testWorkspaceID,
		ClientLogs: &FeedbackClientLogs{
			Errors: []FeedbackClientLogError{{At: 1, Source: "window", Message: "boom"}},
		},
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var description string
	if err := testPool.QueryRow(context.Background(),
		`SELECT description FROM issue WHERE id = $1`, parseUUID(*resp.IssueID),
	).Scan(&description); err != nil {
		t.Fatalf("load card description: %v", err)
	}
	if strings.Contains(description, "![Report screenshot]") {
		t.Fatalf("card should not link a screenshot it does not have:\n%s", description)
	}
	if !strings.Contains(description, "Client logs (1 errors, 0 API calls)") {
		t.Fatalf("card missing client-log summary:\n%s", description)
	}
}

func TestMarkFeedbackTriagedOnLeavingTriage(t *testing.T) {
	clearFeedbackForTestUser(t)

	var feedbackID, issueID string
	if err := testPool.QueryRow(
		context.Background(),
		`INSERT INTO feedback (user_id, workspace_id, message, type, status)
		 VALUES ($1, $2, 'triage me', 'mmx', 'new') RETURNING id`,
		parseUUID(testUserID), parseUUID(testWorkspaceID),
	).Scan(&feedbackID); err != nil {
		t.Fatalf("insert feedback: %v", err)
	}
	if err := testPool.QueryRow(
		context.Background(),
		`INSERT INTO issue (workspace_id, title, status, priority, creator_type, creator_id, position, number)
		 VALUES ($1, 'triage card', 'triage', 'none', 'member', $2, 0, 999999) RETURNING id`,
		parseUUID(testWorkspaceID), parseUUID(testUserID),
	).Scan(&issueID); err != nil {
		t.Fatalf("insert card: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE id = $1::uuid`, issueID)
		testPool.Exec(context.Background(), `DELETE FROM feedback WHERE id = $1::uuid`, feedbackID)
	})
	if _, err := testPool.Exec(
		context.Background(),
		`UPDATE feedback SET issue_id = $1::uuid WHERE id = $2::uuid`, issueID, feedbackID,
	); err != nil {
		t.Fatalf("link feedback: %v", err)
	}

	marked, err := testHandler.Queries.MarkFeedbackTriaged(context.Background(), parseUUID(issueID))
	if err != nil {
		t.Fatalf("mark triaged: %v", err)
	}
	if marked.Status != "triaged" {
		t.Fatalf("status = %q, want triaged", marked.Status)
	}
	if !marked.TriagedAt.Valid {
		t.Fatal("expected triaged_at set")
	}
}

// testPNG is the smallest valid PNG (1x1). Magic bytes + IHDR + IEND.
var testPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
	0xDE, 0x00, 0x00, 0x00, 0x0C, 0x49, 0x44, 0x41,
	0x54, 0x08, 0xD7, 0x63, 0xF8, 0xFF, 0xFF, 0x3F,
	0x00, 0x05, 0xFE, 0x02, 0xFE, 0xDC, 0xCC, 0x59,
	0xE7, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4E,
	0x44, 0xAE, 0x42, 0x60, 0x82,
}

func feedbackMultipartRequest(t *testing.T, report string, screenshot []byte, filename string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("report", report); err != nil {
		t.Fatal(err)
	}
	if screenshot != nil {
		part, err := writer.CreateFormFile("screenshot", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(screenshot); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/feedback", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-User-ID", testUserID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	return req
}

func useFeedbackTestStorage(t *testing.T) *mockStorage {
	t.Helper()
	store := &mockStorage{}
	orig := testHandler.Storage
	testHandler.Storage = store
	t.Cleanup(func() { testHandler.Storage = orig })
	return store
}

func TestCreateFeedbackMultipartWithScreenshot(t *testing.T) {
	clearFeedbackForTestUser(t)
	store := useFeedbackTestStorage(t)

	reportType := "mmx"
	req := feedbackMultipartRequest(t, `{"message":"island blank on open","type":"`+reportType+`"}`, testPNG, "shot.png")
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var path pgtype.Text
	var purge pgtype.Timestamptz
	if err := testPool.QueryRow(context.Background(),
		`SELECT screenshot_path, purge_after FROM feedback WHERE id = $1`,
		parseUUID(resp.ID),
	).Scan(&path, &purge); err != nil {
		t.Fatalf("load feedback row: %v", err)
	}
	if !path.Valid || !strings.HasPrefix(path.String, "feedback/") || !strings.HasSuffix(path.String, ".png") {
		t.Fatalf("screenshot_path = %q, want feedback/<yyyy-mm>/<id>.png shape", path.String)
	}
	if !purge.Valid {
		t.Fatal("expected purge_after set on screenshot report")
	}
	if got := len(store.files[path.String]); got != len(testPNG) {
		t.Fatalf("stored object = %d bytes, want %d", got, len(testPNG))
	}
}

func TestCreateFeedbackMultipartRejectsNonPNG(t *testing.T) {
	clearFeedbackForTestUser(t)
	useFeedbackTestStorage(t)

	req := feedbackMultipartRequest(t, `{"message":"bad shot","type":"mmx"}`, []byte("not a png"), "shot.png")
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCreateFeedbackMultipartRejectsOversize(t *testing.T) {
	clearFeedbackForTestUser(t)
	useFeedbackTestStorage(t)

	big := make([]byte, feedbackScreenshotMaxBytes+1)
	copy(big, testPNG)
	req := feedbackMultipartRequest(t, `{"message":"huge shot","type":"mmx"}`, big, "shot.png")
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCreateFeedbackMultipartMissingStorage(t *testing.T) {
	clearFeedbackForTestUser(t)
	// testHandler.Storage is nil in the shared suite setup: a screenshot
	// report must fail closed, not store a row pointing at nothing.
	if testHandler.Storage != nil {
		t.Skip("shared handler has storage configured; covered by the happy path")
	}
	req := feedbackMultipartRequest(t, `{"message":"no store","type":"mmx"}`, testPNG, "shot.png")
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d: %s", w.Code, w.Body.String())
	}
}

func TestLegacyFeedbackFilesNoTriageCard(t *testing.T) {
	clearFeedbackForTestUser(t)

	var projectID string
	if err := testPool.QueryRow(context.Background(),
		`INSERT INTO project (workspace_id, title) VALUES ($1, 'Feedback') RETURNING id`,
		parseUUID(testWorkspaceID),
	).Scan(&projectID); err != nil {
		t.Fatalf("create feedback project: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE project_id = $1::uuid`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM project WHERE id = $1::uuid`, projectID)
	})
	t.Setenv("FEEDBACK_TRIAGE_PROJECT_ID", projectID)

	// Legacy Help-menu post: no type. Stored, but no card.
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{Message: "love the product"})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var issueID pgtype.UUID
	if err := testPool.QueryRow(context.Background(),
		`SELECT issue_id FROM feedback WHERE id = $1`, parseUUID(resp.ID),
	).Scan(&issueID); err != nil {
		t.Fatalf("load feedback link: %v", err)
	}
	if issueID.Valid {
		t.Fatalf("legacy post filed card %s, want no card", uuidToString(issueID))
	}
	if resp.TriageStatus != feedbackTriageUnconfigured {
		t.Fatalf("triage_status = %q, want unconfigured for a typeless report", resp.TriageStatus)
	}
	if resp.IssueID != nil || resp.IssueIdentifier != nil {
		t.Fatalf("legacy post response carries card fields: %v / %v", resp.IssueID, resp.IssueIdentifier)
	}
}

func TestTriageCardAssignedToProjectLead(t *testing.T) {
	clearFeedbackForTestUser(t)

	// Feedback project led by the test user as a member lead.
	var projectID string
	if err := testPool.QueryRow(context.Background(),
		`INSERT INTO project (workspace_id, title, lead_type, lead_id)
		 VALUES ($1, 'Feedback', 'member', $2) RETURNING id`,
		parseUUID(testWorkspaceID), parseUUID(testUserID),
	).Scan(&projectID); err != nil {
		t.Fatalf("create feedback project: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE project_id = $1::uuid`, projectID)
		testPool.Exec(context.Background(), `DELETE FROM project WHERE id = $1::uuid`, projectID)
	})
	t.Setenv("FEEDBACK_TRIAGE_PROJECT_ID", projectID)

	reportType := "workflow"
	req := newRequest("POST", "/api/feedback", CreateFeedbackRequest{
		Message:     "assign me",
		Type:        &reportType,
		WorkspaceID: &testWorkspaceID,
	})
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var cardAssignee pgtype.UUID
	var cardAssigneeType pgtype.Text
	if err := testPool.QueryRow(context.Background(),
		`SELECT i.assignee_id, i.assignee_type FROM issue i
		 JOIN feedback f ON f.issue_id = i.id WHERE f.id = $1`,
		parseUUID(resp.ID),
	).Scan(&cardAssignee, &cardAssigneeType); err != nil {
		t.Fatalf("load card assignee: %v", err)
	}
	if !cardAssignee.Valid || uuidToString(cardAssignee) != testUserID {
		t.Fatalf("card assignee = %q, want project lead %q", uuidToString(cardAssignee), testUserID)
	}
	if !cardAssigneeType.Valid || cardAssigneeType.String != "member" {
		t.Fatalf("card assignee_type = %q, want member", cardAssigneeType.String)
	}
}

func TestGetFeedbackScreenshotRoundTrip(t *testing.T) {
	clearFeedbackForTestUser(t)
	store := useFeedbackTestStorage(t)

	reportType := "mcp"
	req := feedbackMultipartRequest(t, `{"message":"see pic","type":"`+reportType+`","workspace_id":"`+testWorkspaceID+`"}`, testPNG, "shot.png")
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("submit: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	get := httptest.NewRequest("GET", "/api/feedback/"+resp.ID+"/screenshot", nil)
	get.Header.Set("X-User-ID", testUserID)
	get.Header.Set("X-Workspace-ID", testWorkspaceID)
	get = withURLParam(get, "id", resp.ID)
	gw := httptest.NewRecorder()
	testHandler.GetFeedbackScreenshot(gw, get)
	if gw.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", gw.Code, gw.Body.String())
	}
	if ct := gw.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content-type = %q, want image/png", ct)
	}
	if !bytes.Equal(gw.Body.Bytes(), testPNG) {
		t.Fatal("screenshot bytes differ from upload")
	}
	_ = store
}

func TestSweepFeedbackScreenshotsExpiresFiles(t *testing.T) {
	clearFeedbackForTestUser(t)
	store := useFeedbackTestStorage(t)
	ctx := context.Background()

	var feedbackID pgtype.UUID
	var key string
	if err := testPool.QueryRow(ctx,
		`INSERT INTO feedback (user_id, workspace_id, message, screenshot_path, purge_after)
		 VALUES ($1, $2, 'old pic', 'feedback/2025-01/expired.png', now() - interval '1 hour')
		 RETURNING id`,
		parseUUID(testUserID), parseUUID(testWorkspaceID),
	).Scan(&feedbackID); err != nil {
		t.Fatalf("insert expired feedback: %v", err)
	}
	key = "feedback/2025-01/expired.png"
	if _, err := store.Upload(ctx, key, testPNG, "image/png", "expired.png"); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM feedback WHERE id = $1`, feedbackID)
	})

	deleted, err := SweepFeedbackScreenshots(ctx, testHandler.Queries, store, 100)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}
	if _, ok := store.files[key]; ok {
		t.Fatal("expected object deleted from store")
	}
	var path pgtype.Text
	if err := testPool.QueryRow(ctx,
		`SELECT screenshot_path FROM feedback WHERE id = $1`, feedbackID,
	).Scan(&path); err != nil {
		t.Fatalf("load feedback row: %v", err)
	}
	if path.Valid {
		t.Fatalf("screenshot_path = %q, want NULL (row kept)", path.String)
	}
	var message string
	if err := testPool.QueryRow(ctx,
		`SELECT message FROM feedback WHERE id = $1`, feedbackID,
	).Scan(&message); err != nil {
		t.Fatalf("text row gone: %v", err)
	}
}

func TestMarkFeedbackTriagedShortensRetention(t *testing.T) {
	clearFeedbackForTestUser(t)
	ctx := context.Background()

	var feedbackID, issueID string
	if err := testPool.QueryRow(ctx,
		`INSERT INTO feedback (user_id, workspace_id, message, type, status, screenshot_path, purge_after)
		 VALUES ($1, $2, 'triage me', 'mmx', 'new', 'feedback/2026-12/shot.png', now() + interval '60 days') RETURNING id`,
		parseUUID(testUserID), parseUUID(testWorkspaceID),
	).Scan(&feedbackID); err != nil {
		t.Fatalf("insert feedback: %v", err)
	}
	if err := testPool.QueryRow(ctx,
		`INSERT INTO issue (workspace_id, title, status, priority, creator_type, creator_id, position, number)
		 VALUES ($1, 'triage card', 'triage', 'none', 'member', $2, 0, 999998) RETURNING id`,
		parseUUID(testWorkspaceID), parseUUID(testUserID),
	).Scan(&issueID); err != nil {
		t.Fatalf("insert card: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM issue WHERE id = $1::uuid`, issueID)
		testPool.Exec(ctx, `DELETE FROM feedback WHERE id = $1::uuid`, feedbackID)
	})
	if _, err := testPool.Exec(ctx,
		`UPDATE feedback SET issue_id = $1::uuid WHERE id = $2::uuid`, issueID, feedbackID,
	); err != nil {
		t.Fatalf("link feedback: %v", err)
	}
	marked, err := testHandler.Queries.MarkFeedbackTriaged(ctx, parseUUID(issueID))
	if err != nil {
		t.Fatalf("mark triaged: %v", err)
	}
	if !marked.PurgeAfter.Valid {
		t.Fatal("expected purge_after set")
	}
	var days float64
	if err := testPool.QueryRow(ctx,
		`SELECT EXTRACT(EPOCH FROM (purge_after - now())) / 86400 FROM feedback WHERE id = $1::uuid`, feedbackID,
	).Scan(&days); err != nil {
		t.Fatalf("load purge_after: %v", err)
	}
	if days < 2.9 || days > 3.1 {
		t.Fatalf("purge_after = %.2f days out, want ~3d", days)
	}
}

func TestGetFeedbackDetailForeignWorkspace(t *testing.T) {
	if testPool == nil {
		t.Skip("test database not available")
	}
	ctx := context.Background()
	var foreignWorkspaceID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ('Feedback Foreign', 'feedback-foreign', '', 'FBF')
		RETURNING id
	`).Scan(&foreignWorkspaceID); err != nil {
		t.Fatalf("seed foreign workspace: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM workspace WHERE id = $1`, foreignWorkspaceID) })

	var feedbackID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO feedback (user_id, workspace_id, message, status)
		VALUES ($1, $2, 'foreign report', 'new')
		RETURNING id
	`, parseUUID(testUserID), parseUUID(foreignWorkspaceID)).Scan(&feedbackID); err != nil {
		t.Fatalf("insert feedback: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM feedback WHERE id = $1`, feedbackID) })

	req := newRequest("GET", "/api/feedback/"+feedbackID, nil)
	req = withURLParam(req, "id", feedbackID)
	w := httptest.NewRecorder()
	testHandler.GetFeedbackDetail(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for non-member", w.Code)
	}
}

func TestPatchFeedbackForeignWorkspace(t *testing.T) {
	if testPool == nil {
		t.Skip("test database not available")
	}
	ctx := context.Background()
	var foreignWorkspaceID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ('Feedback Foreign2', 'feedback-foreign2', '', 'FBG')
		RETURNING id
	`).Scan(&foreignWorkspaceID); err != nil {
		t.Fatalf("seed foreign workspace: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM workspace WHERE id = $1`, foreignWorkspaceID) })

	var feedbackID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO feedback (user_id, workspace_id, message, status)
		VALUES ($1, $2, 'foreign report', 'new')
		RETURNING id
	`, parseUUID(testUserID), parseUUID(foreignWorkspaceID)).Scan(&feedbackID); err != nil {
		t.Fatalf("insert feedback: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM feedback WHERE id = $1`, feedbackID) })

	req := newRequest("PATCH", "/api/feedback/"+feedbackID, map[string]any{"action": "dismiss"})
	req = withURLParam(req, "id", feedbackID)
	w := httptest.NewRecorder()
	testHandler.PatchFeedback(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for non-member", w.Code)
	}
}

func TestGetFeedbackScreenshotForeignWorkspace(t *testing.T) {
	if testPool == nil {
		t.Skip("test database not available")
	}
	ctx := context.Background()
	var foreignWorkspaceID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ('Feedback Foreign3', 'feedback-foreign3', '', 'FBH')
		RETURNING id
	`).Scan(&foreignWorkspaceID); err != nil {
		t.Fatalf("seed foreign workspace: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM workspace WHERE id = $1`, foreignWorkspaceID) })

	var feedbackID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO feedback (user_id, workspace_id, message, status, screenshot_path)
		VALUES ($1, $2, 'foreign shot', 'new', 'feedback/2026-12/foreign.png')
		RETURNING id
	`, parseUUID(testUserID), parseUUID(foreignWorkspaceID)).Scan(&feedbackID); err != nil {
		t.Fatalf("insert feedback: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM feedback WHERE id = $1`, feedbackID) })

	req := newRequest("GET", "/api/feedback/"+feedbackID+"/screenshot", nil)
	req = withURLParam(req, "id", feedbackID)
	w := httptest.NewRecorder()
	testHandler.GetFeedbackScreenshot(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for non-member", w.Code)
	}
}

func TestPatchFeedbackFileCardBackfill(t *testing.T) {
	clearFeedbackForTestUser(t)
	ctx := context.Background()

	var projectID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO project (workspace_id, title) VALUES ($1, 'Feedback Backfill') RETURNING id
	`, parseUUID(testWorkspaceID)).Scan(&projectID); err != nil {
		t.Fatalf("create feedback project: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM issue WHERE project_id = $1::uuid`, projectID)
		testPool.Exec(ctx, `DELETE FROM project WHERE id = $1::uuid`, projectID)
	})

	t.Setenv("FEEDBACK_TRIAGE_PROJECT_ID", projectID)

	// report stored while triage was unconfigured: no issue link
	var feedbackID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO feedback (user_id, workspace_id, message, type, severity, status, metadata)
		VALUES ($1, $2, 'backfill me', 'mcp', 'high', 'new', '{"url":"http://x","host":{"host":"h"}}'::jsonb)
		RETURNING id
	`, parseUUID(testUserID), parseUUID(testWorkspaceID)).Scan(&feedbackID); err != nil {
		t.Fatalf("insert feedback: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM feedback WHERE id = $1`, feedbackID) })

	req := newRequest("PATCH", "/api/feedback/"+feedbackID, map[string]any{"action": "file_card"})
	req = withURLParam(req, "id", feedbackID)
	w := httptest.NewRecorder()
	testHandler.PatchFeedback(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["triage_status"] != feedbackTriageFiled {
		t.Fatalf("triage_status = %v, want filed", resp["triage_status"])
	}
	if resp["issue_id"] == nil || resp["issue_id"] == "" {
		t.Fatalf("issue_id missing in response: %v", resp)
	}
	// verify DB linked
	var issueID pgtype.UUID
	if err := testPool.QueryRow(ctx, `SELECT issue_id FROM feedback WHERE id = $1`, parseUUID(feedbackID)).Scan(&issueID); err != nil {
		t.Fatalf("load feedback: %v", err)
	}
	if !issueID.Valid {
		t.Fatal("expected feedback row linked after file_card")
	}
}

func TestGetFeedbackScreenshotSignedURL(t *testing.T) {
	clearFeedbackForTestUser(t)
	store := useFeedbackTestStorage(t)

	req := feedbackMultipartRequest(t, `{"message":"signed pic","type":"mcp","workspace_id":"`+testWorkspaceID+`"}`, testPNG, "shot.png")
	w := httptest.NewRecorder()
	testHandler.CreateFeedback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("submit: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp FeedbackResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	sig := feedbackScreenshotSig(resp.ID)

	// valid sig, no session/bearer -> 200
	get := httptest.NewRequest("GET", "/api/feedback/"+resp.ID+"/screenshot?sig="+sig, nil)
	get = withURLParam(get, "id", resp.ID)
	gw := httptest.NewRecorder()
	testHandler.GetFeedbackScreenshot(gw, get)
	if gw.Code != http.StatusOK {
		t.Fatalf("valid sig: expected 200, got %d: %s", gw.Code, gw.Body.String())
	}
	if cc := gw.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("cache-control = %q, want no-store", cc)
	}

	// bad sig -> 404
	bad := httptest.NewRequest("GET", "/api/feedback/"+resp.ID+"/screenshot?sig=deadbeef", nil)
	bad = withURLParam(bad, "id", resp.ID)
	bw := httptest.NewRecorder()
	testHandler.GetFeedbackScreenshot(bw, bad)
	if bw.Code != http.StatusNotFound {
		t.Fatalf("bad sig: expected 404, got %d", bw.Code)
	}

	// other report's sig -> 404
	otherReq := feedbackMultipartRequest(t, `{"message":"other signed pic","type":"mcp","workspace_id":"`+testWorkspaceID+`"}`, testPNG, "other.png")
	ow := httptest.NewRecorder()
	testHandler.CreateFeedback(ow, otherReq)
	if ow.Code != http.StatusCreated {
		t.Fatalf("second submit: expected 201, got %d: %s", ow.Code, ow.Body.String())
	}
	var otherResp FeedbackResponse
	if err := json.NewDecoder(ow.Body).Decode(&otherResp); err != nil {
		t.Fatalf("decode second response: %v", err)
	}
	otherSig := feedbackScreenshotSig(otherResp.ID)
	cross := httptest.NewRequest("GET", "/api/feedback/"+resp.ID+"/screenshot?sig="+otherSig, nil)
	cross = withURLParam(cross, "id", resp.ID)
	cw := httptest.NewRecorder()
	testHandler.GetFeedbackScreenshot(cw, cross)
	if cw.Code != http.StatusNotFound {
		t.Fatalf("other report's sig: expected 404, got %d", cw.Code)
	}
	_ = store
}

// TestFeedbackTriageSettingsValidationRejectsForeignProjects covers the M-843
// settings contract on both writers of workspace.settings: the dedicated
// /feedback-triage endpoint and the generic workspace PATCH the Settings UI
// also uses. A routing target must resolve inside the destination workspace,
// or the triage loop would file cards into an unrelated project. Matches the
// card's acceptance: "project ids must be projects in the target workspace".
func TestFeedbackTriageSettingsValidationRejectsForeignProjects(t *testing.T) {
	ctx := context.Background()

	const slug = "handler-tests-feedback-triage-settings"
	_, _ = testPool.Exec(ctx, `DELETE FROM workspace WHERE slug = $1`, slug)

	wsID := dbfx.Insert(t, "workspace", testutil.Cols{
		"name": "Handler Test Triage Settings",
		"slug": slug,
	})
	dbfx.Exec(t, `
INSERT INTO member (workspace_id, user_id, role)
VALUES ($1, $2, 'owner')
`, wsID, testUserID)

	otherWS := dbfx.Insert(t, "workspace", testutil.Cols{
		"name": "Handler Test Triage Other",
		"slug": slug + "-other",
	})
	foreignProject := dbfx.Insert(t, "project", testutil.Cols{
		"workspace_id": otherWS,
		"title":        "Other workspace project",
	})

	storedSettings := func() string {
		var raw string
		dbfx.QueryRow(t, `SELECT settings::text FROM workspace WHERE id = $1`, wsID).Scan(&raw)
		return raw
	}

	t.Run("generic settings patch rejects a foreign project without persisting", func(t *testing.T) {
		req := newRequest("PATCH", "/api/workspaces/"+wsID, map[string]any{
			"settings": map[string]any{
				"feedback_triage": map[string]any{
					"enabled":            true,
					"default_project_id": foreignProject,
				},
			},
		})
		req = withURLParam(req, "id", wsID)
		testutil.Call(t, testHandler.UpdateWorkspace, req).Want(http.StatusBadRequest)

		if got := storedSettings(); strings.Contains(got, "feedback_triage") {
			t.Fatalf("rejected settings write must not persist, got %s", got)
		}
	})

	t.Run("generic settings patch rejects an invalid target workspace", func(t *testing.T) {
		req := newRequest("PATCH", "/api/workspaces/"+wsID, map[string]any{
			"settings": map[string]any{
				"feedback_triage": map[string]any{
					"target_workspace_id": "not-a-uuid",
				},
			},
		})
		req = withURLParam(req, "id", wsID)
		testutil.Call(t, testHandler.UpdateWorkspace, req).Want(http.StatusBadRequest)
	})

	t.Run("generic settings patch accepts projects in the destination workspace", func(t *testing.T) {
		project := dbfx.Insert(t, "project", testutil.Cols{
			"workspace_id": wsID,
			"title":        "Triage",
		})
		req := newRequest("PATCH", "/api/workspaces/"+wsID, map[string]any{
			"settings": map[string]any{
				"feedback_triage": map[string]any{
					"enabled":            true,
					"default_project_id": project,
					"routes_by_type":     map[string]any{"mcp": project},
				},
			},
		})
		req = withURLParam(req, "id", wsID)
		testutil.Call(t, testHandler.UpdateWorkspace, req).Want(http.StatusOK)

		if got := storedSettings(); !strings.Contains(got, project) {
			t.Fatalf("valid settings write should persist, got %s", got)
		}
	})

	t.Run("dedicated endpoint rejects a foreign project", func(t *testing.T) {
		req := newRequest("PUT", "/api/workspaces/"+wsID+"/feedback-triage", map[string]any{
			"enabled":            true,
			"default_project_id": foreignProject,
		})
		req = withURLParam(req, "id", wsID)
		testutil.Call(t, testHandler.UpdateFeedbackTriageSettings, req).Want(http.StatusBadRequest)
	})
}
