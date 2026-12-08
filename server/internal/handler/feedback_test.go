package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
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
