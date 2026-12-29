package main

import (
	"github.com/multica-ai/multica/server/internal/featureflags"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// contextSummaryProbeFlags turns the default-off digest flag on for the
// private-route probe. Without it every digest answer would be a gate 404 and
// the missing-id comparison would prove nothing. Kept in a fork-owned test file
// so the upstream route probe carries no MMX-specific flag plumbing.
func contextSummaryProbeFlags() *featureflag.Service {
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxContextSummary, featureflag.Rule{Default: true})
	// M-1062: same reasoning for the default-off threads flag — the policy
	// route must reach its handler for the probe to prove anything.
	provider.Set(featureflags.MmxThreads, featureflag.Rule{Default: true})
	return featureflag.NewService(provider)
}

// seedContextSummaryDigest gives the route probe an existing digest for the
// fixture's private issue, so an insider's answer differs from a missing id.
func seedContextSummaryDigest(f *privateRouteFixture) string {
	issueID := f.issue()
	f.once("context-summary-digest", func() string {
		return f.fx.Insert(f.t, "mmx_context_summary", dbfx.Cols{
			"workspace_id": f.fx.WorkspaceID,
			"scope_type":   "issue",
			"scope_id":     issueID,
			"summary_md":   "probe digest",
			"watermark_at": dbfx.Raw("now() - interval '1 hour'"),
			"model":        "probe",
		})
	})
	return issueID
}

// seedThread gives the route probe an existing project thread over the
// fixture's private issue, so an insider's policy answer differs from a
// missing id.
func seedThread(f *privateRouteFixture) string {
	issueID := f.issue()
	return f.once("thread", func() string {
		return f.fx.Insert(f.t, "mmx_thread", dbfx.Cols{
			"workspace_id": f.fx.WorkspaceID,
			"project_id":   f.projectID,
			"issue_id":     issueID,
		})
	})
}

// seedMmxTaskIntake gives the route probe an existing intake for the
// fixture's private issue, so an insider's answer differs from a missing id.
func seedMmxTaskIntake(f *privateRouteFixture) string {
	issueID := f.issue()
	f.once("mmx-task-intake", func() string {
		return f.fx.Insert(f.t, "mmx_task_intake", dbfx.Cols{
			"issue_id":        issueID,
			"complexity_tier": "C3",
			"locked_at":       dbfx.Raw("now()"),
		})
	})
	return issueID
}
