package handler

import (
	"reflect"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// M-1284: the default issue timeline read (view=timeline) must carry the same
// run stamp as history so execution-log badges, the header run chip, inline
// comment runs and session costs render on the default view.
func TestIssueTimelineCarriesRunStamp(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := newFamilyFixture(t)
	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id":   testWorkspaceID,
		"name":           "timeline-tier",
		"idx":            0,
		"provider":       "timeline-provider",
		"model":          "timeline-model",
		"provider_slots": 1,
		"enabled":        true,
		"manual_only":    false,
		"auto_pick":      true,
	})
	taskID := f.task(t, f.parentID, "completed")
	dbfx.Exec(t, `UPDATE agent_task_queue
		SET session_id='timeline-session', model_override='timeline-provider/timeline-model',
		    tier_id=$2, tier_member_id=$2, tier_explicit=true, tier_parked=true,
		    tier_quality_fallback=true, tier_quality_unverified=true
		WHERE id=$1`, taskID, tierID)

	timeline := runsRequest(t, f.parentID, "view=timeline")
	history := runsRequest(t, f.parentID, "")
	if len(timeline) == 0 || len(history) == 0 {
		t.Fatal("missing task runs")
	}
	var got *AgentTaskResponse
	for i := range timeline {
		if timeline[i].ID == taskID {
			got = &timeline[i]
			break
		}
	}
	if got == nil {
		t.Fatal("timeline dropped the run")
	}
	var historyRow *AgentTaskResponse
	for i := range history {
		if history[i].ID == taskID {
			historyRow = &history[i]
			break
		}
	}
	if historyRow == nil {
		t.Fatal("history dropped the run")
	}
	if got.TierID != tierID || got.TierName != "timeline-tier" || got.TierMemberID != tierID ||
		got.ModelOverride != "timeline-provider/timeline-model" || got.SessionID != "timeline-session" ||
		!got.TierExplicit || !got.TierParked || !got.TierQualityFallback || !got.TierQualityUnverified {
		t.Fatalf("timeline dropped the run stamp: %+v", *got)
	}
	want := issueTimelineTaskResponse(*historyRow)
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("timeline differs from history projection:\n got: %+v\nwant: %+v", *got, want)
	}
}
