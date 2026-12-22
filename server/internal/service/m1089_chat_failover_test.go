package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestM1089ChatFailoverInheritsInput(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	// build tier A member id
	memberIDs := tierMemberIDsStr(t, f.tierA)
	var memberID pgtype.UUID
	if len(memberIDs) > 0 {
		memberID = util.MustParseUUID(memberIDs[0])
	}
	chatSessionID := f.fx.ChatSession(t, f.agentID)
	
	failed := db.AgentTaskQueue{
		ID:             dbid.NewV7(),
		AgentID:        util.MustParseUUID(f.agentID),
		IssueID:        util.MustParseUUID(f.issueID),
		ChatSessionID:  util.MustParseUUID(chatSessionID),
		TierID:         util.MustParseUUID(f.tierA),
		TierMemberID:   memberID,
		Priority:       0,
		RuntimeID:      util.MustParseUUID(f.rtA),
		OriginatorUserID: pgtype.UUID{},
	}
	// set chat_input_task_id via the field
	failed.ChatInputTaskID = dbid.NewV7()

	replID, ok := f.svc.failoverChatTierRun(ctx, failed, taskfailure.ReasonAgentProviderQuotaLimit.String())
	if !ok {
		t.Fatalf("failoverChatTierRun returned false")
	}
	// verify replacement chat task carries the same chat_input_task_id
	replTask, err := f.q.GetAgentTask(ctx, util.MustParseUUID(replID))
	if err != nil {
		t.Fatal(err)
	}
	if !replTask.ChatInputTaskID.Valid || replTask.ChatInputTaskID != failed.ChatInputTaskID {
		t.Fatalf("replacement chat_input_task_id = %v, want %v", replTask.ChatInputTaskID, failed.ChatInputTaskID)
	}
	_ = testutil.New
}

func tierMemberIDsStr(t *testing.T, tierID string) []string {
	t.Helper()
	rows, err := sharedTestPool(t).Query(context.Background(),
		`SELECT id FROM model_tier_member WHERE tier_id = $1::uuid ORDER BY position`, tierID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

