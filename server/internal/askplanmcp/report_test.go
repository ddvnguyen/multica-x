package askplanmcp

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestReportPostsFeedbackWithAgentHost is M-787 S4's core mapping: report_issue
// → POST /api/feedback with host "agent" (never a caller-supplied host), and
// the success text carries the report id with no park notice.
func TestReportPostsFeedbackWithAgentHost(t *testing.T) {
	var rec recorded
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"fb-1","created_at":"2026-12-08T00:00:00Z"}`)
	}, &rec)
	text := toolText(t, callOne(t, client, "report_issue",
		`{"text":"Island crashed on open","type":"mmx","severity":"high","related_issue":"M-791"}`))
	if rec.method != "POST" || rec.path != "/api/feedback" {
		t.Errorf("got %s %s, want POST /api/feedback", rec.method, rec.path)
	}
	if rec.auth != "Bearer "+testToken {
		t.Errorf("auth = %q", rec.auth)
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("sent body: %v", err)
	}
	if sent["message"] != "Island crashed on open\n\nrelated issue: M-791" {
		t.Errorf("message = %q", sent["message"])
	}
	if sent["type"] != "mmx" || sent["severity"] != "high" {
		t.Errorf("type/severity = %v/%v, want mmx/high", sent["type"], sent["severity"])
	}
	host, _ := sent["host"].(map[string]any)
	if host == nil || host["host"] != "agent" {
		t.Errorf("host = %v, want agent host", sent["host"])
	}
	if !strings.Contains(text, "fb-1") {
		t.Errorf("success text should carry the report id: %s", text)
	}
	if strings.Contains(text, "blocked") {
		t.Errorf("a report must not park the task: %s", text)
	}
}

// TestReportDefaultsTypeOther verifies an omitted type defaults to other,
// matching the CLI default and the metric's fallback shape.
func TestReportDefaultsTypeOther(t *testing.T) {
	var rec recorded
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"fb-2","created_at":"2026-12-08T00:00:00Z"}`)
	}, &rec)
	toolText(t, callOne(t, client, "report_issue", `{"text":"Something feels off"}`))
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("sent body: %v", err)
	}
	if sent["type"] != "other" {
		t.Errorf("type = %v, want other", sent["type"])
	}
	if _, ok := sent["severity"]; ok {
		t.Errorf("severity should be omitted when unset, got %v", sent["severity"])
	}
}

// TestReportValidationIsToolErrorWithoutHTTP mirrors the edge checks: every
// rejection happens locally with the handler's wording, and nothing reaches
// multica-be.
func TestReportValidationIsToolErrorWithoutHTTP(t *testing.T) {
	long := strings.Repeat("x", ReportTextLimit+1)
	cases := []struct {
		name string
		args string
		want string
	}{
		{"empty text", `{"text":"   "}`, "text is required"},
		{"too long", fmt.Sprintf(`{"text":%q}`, long), "must be 1 to"},
		{"bad type", `{"text":"Broken","type":"sms"}`, "type must be one of"},
		{"bad severity", `{"text":"Broken","severity":"urgent"}`, "severity must be one of"},
		{"long related", fmt.Sprintf(`{"text":"Broken","related_issue":%q}`,
			strings.Repeat("y", ReportIssueIDLimit+1)), "related_issue must be at most"},
		{"long version", fmt.Sprintf(`{"text":"Broken","version":%q}`,
			strings.Repeat("z", ReportVersionLimit+1)), "version must be at most"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hit := false
			client := testClient(t, func(http.ResponseWriter, *http.Request) { hit = true }, &recorded{})
			text := toolErrorText(t, callOne(t, client, "report_issue", tc.args))
			if !strings.Contains(text, tc.want) {
				t.Errorf("error = %q, want it to contain %q", text, tc.want)
			}
			if hit {
				t.Error("invalid arguments must not reach multica-be")
			}
		})
	}
}

// TestReportCaseInsensitiveType normalizes the enum the same way the handler
// does (lowercase at the edge).
func TestReportCaseInsensitiveType(t *testing.T) {
	var rec recorded
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"fb-3","created_at":"2026-12-08T00:00:00Z"}`)
	}, &rec)
	toolText(t, callOne(t, client, "report_issue", `{"text":"Flaky lane","type":"MCP"}`))
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatalf("sent body: %v", err)
	}
	if sent["type"] != "mcp" {
		t.Errorf("type = %v, want lowercased mcp", sent["type"])
	}
}

// TestReportRefusalIsToolError carries a non-2xx answer back verbatim, so an
// agent sees the server's reason (e.g. rate limit) without a second read.
func TestReportRefusalIsToolError(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":"too many feedback submissions"}`)
	}, nil)
	text := toolErrorText(t, callOne(t, client, "report_issue", `{"text":"Spam?"}`))
	if !strings.Contains(text, "429") || !strings.Contains(text, "too many feedback submissions") {
		t.Errorf("error = %q, want status and body", text)
	}
}
