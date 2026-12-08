package handler

import (
	"fmt"
	"testing"

	"github.com/multica-ai/multica/server/internal/askplanmcp"
)

// TestAskPlanMCPToolLimitsMatchHandler pins the S1-A2 tool server's limit
// constants to this file's `const` block (the authority). askplanmcp cannot
// link package handler in production — it would drag the whole HTTP stack
// into the CLI binary — so the numbers are duplicated there and this named
// parity test makes drift a test failure instead of an edge where the MCP
// schema advertises one limit and validateAskRequest enforces another.
// PlanTitleLimit is deliberately absent: its counterpart is a literal 200 in
// SubmitPlan with no named constant to compare against.
func TestAskPlanMCPToolLimitsMatchHandler(t *testing.T) {
	cases := []struct {
		name    string
		handler int
		tool    int
	}{
		{"askMaxQuestions", askMaxQuestions, askplanmcp.AskMaxQuestions},
		{"askMinOptions", askMinOptions, askplanmcp.AskMinOptions},
		{"askMaxOptions", askMaxOptions, askplanmcp.AskMaxOptions},
		{"askPromptLimit", askPromptLimit, askplanmcp.AskPromptLimit},
		{"askContextLimit", askContextLimit, askplanmcp.AskContextLimit},
		{"askLabelLimit", askLabelLimit, askplanmcp.AskLabelLimit},
		{"askDescriptionLimit", askDescriptionLimit, askplanmcp.AskDescriptionLimit},
		{"askTimeoutMinSeconds", askTimeoutMinSeconds, askplanmcp.AskTimeoutMinSeconds},
		{"askTimeoutMaxSeconds", askTimeoutMaxSeconds, askplanmcp.AskTimeoutMaxSeconds},
		{"planMaxSections", planMaxSections, askplanmcp.PlanMaxSections},
		{"planSectionCharMax", planSectionCharMax, askplanmcp.PlanSectionCharMax},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.handler != tc.tool {
				t.Errorf("%s = %d on the tool side but %d in handler/askplan.go — the MCP schema and the server edge must agree",
					tc.name, tc.tool, tc.handler)
			}
		})
	}
}

// TestReportToolLimitsMatchHandler pins the report_issue tool's limits to
// the feedback edge (feedback.go, M-788 S1): the message cap and the
// type/severity allow-lists. The tool duplicates them (a stdio server must
// not link the HTTP handler package) and this test makes drift a failure
// instead of an edge where the schema advertises one thing and the edge
// enforces another.
func TestReportToolLimitsMatchHandler(t *testing.T) {
	if askplanmcp.ReportTextLimit != feedbackMaxMessageLen {
		t.Errorf("ReportTextLimit = %d but feedbackMaxMessageLen = %d — the tool schema and the feedback edge must agree",
			askplanmcp.ReportTextLimit, feedbackMaxMessageLen)
	}
	if fmt.Sprint(askplanmcp.ReportTypes) != fmt.Sprint(validFeedbackTypes) {
		t.Errorf("ReportTypes = %v but validFeedbackTypes = %v — update both sides together",
			askplanmcp.ReportTypes, validFeedbackTypes)
	}
	if fmt.Sprint(askplanmcp.ReportSeverities) != fmt.Sprint(validFeedbackSeverities) {
		t.Errorf("ReportSeverities = %v but validFeedbackSeverities = %v — update both sides together",
			askplanmcp.ReportSeverities, validFeedbackSeverities)
	}
}
