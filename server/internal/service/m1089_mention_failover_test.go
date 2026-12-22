package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/dbid"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestM1089FailoverMentionedAgent(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	secondAgent := f.fx.Agent(t, "second-agent", f.rtA, testutil.Cols{"owner_id": f.fx.UserID})
	if _, err := f.pool.Exec(ctx, `UPDATE issue SET assignee_type='agent', assignee_id=$2 WHERE id=$1`, f.issueID, util.MustParseUUID(secondAgent)); err != nil {
		t.Fatal(err)
	}
	mids := tierMemberIDsStr(t, f.tierA)
	var memberID pgtype.UUID
	if len(mids) > 0 {
		memberID = util.MustParseUUID(mids[0])
	}
	failed := db.AgentTaskQueue{
		ID:               dbid.NewV7(),
		AgentID:          util.MustParseUUID(f.agentID),
		IssueID:          util.MustParseUUID(f.issueID),
		TierID:           util.MustParseUUID(f.tierA),
		TierMemberID:     memberID,
		Priority:         0,
		RuntimeID:        util.MustParseUUID(f.rtA),
		OriginatorUserID: pgtype.UUID{},
	}
	replID, ok := f.svc.failoverTierRun(ctx, failed, taskfailure.ReasonAgentProviderQuotaLimit.String(), turnInterruptedEvidence{})
	if !ok {
		t.Fatalf("failoverTierRun returned false")
	}
	replTask, err := f.q.GetAgentTask(ctx, util.MustParseUUID(replID))
	if err != nil {
		t.Fatal(err)
	}
	if replTask.AgentID != util.MustParseUUID(f.agentID) {
		t.Fatalf("replacement agent = %s, want mentioned agent %s", replTask.AgentID, f.agentID)
	}
}
