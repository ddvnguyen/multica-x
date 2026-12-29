package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// EnqueueDocCommentTaskWithTier routes doc discussion runs through the
// fork-owned tier-aware enqueue when the agent is a Role or uses tiers.
// Plain runtime-bound agents keep the upstream path unchanged.
func (s *TaskService) EnqueueDocCommentTaskWithTier(ctx context.Context, agent db.Agent, doc db.Doc, comment db.DocComment) (task db.AgentTaskQueue, merged bool, err error) {
	if !agent.UseTiers && !roleRunEnabled(ctx, s, agent) {
		return s.EnqueueDocCommentTask(ctx, agent, doc, comment)
	}
	return s.enqueueDocCommentTaskTiered(ctx, agent, doc, comment)
}

// enqueueDocCommentTaskTiered mirrors upstream EnqueueDocCommentTask but
// resolves the agent's tier before inserting so a runtime-less Role or
// use_tiers agent receives a runtime and tier stamp on the task row.
func (s *TaskService) enqueueDocCommentTaskTiered(ctx context.Context, agent db.Agent, doc db.Doc, comment db.DocComment) (task db.AgentTaskQueue, merged bool, err error) {
	if agent.ArchivedAt.Valid {
		return db.AgentTaskQueue{}, false, fmt.Errorf("agent is archived")
	}
	threadID := comment.ID
	if comment.ParentID.Valid {
		threadID = comment.ParentID
	}

	attr := s.attributionFromDocComment(ctx, comment)
	attr, err = s.applyAttributionFallback(ctx, attr, agent)
	if err != nil {
		return db.AgentTaskQueue{}, false, err
	}
	attrSource, attrDelegatedFrom, attrEvidenceKind, attrEvidenceRef := attributionCreateParams(ctx, attr)
	contextJSON, err := json.Marshal(DocCommentContext{Type: DocCommentContextType, WorkspaceID: util.UUIDToString(doc.WorkspaceID)})
	if err != nil {
		return db.AgentTaskQueue{}, false, fmt.Errorf("marshal doc comment context: %w", err)
	}
	summary := pgtype.Text{}
	if text := truncateForSummary(comment.Content, triggerSummaryMaxLen); text != "" {
		summary = pgtype.Text{String: text, Valid: true}
	}
	overlay, err := s.buildRuntimeMCPOverlay(ctx, attr.UserID, agent)
	if err != nil {
		return db.AgentTaskQueue{}, false, err
	}
	tierRes, tierParked, tierQueuedOnly, err := s.applyTierResolutionWithOverride(ctx, agent, pgtype.UUID{}, nil, TierTriggerOverride{}, attr.UserID)
	if err != nil {
		return db.AgentTaskQueue{}, false, err
	}
	tierExplicit := tierExplicitFlag(tierRes.tierID, TierTriggerOverride{})

	err = s.runInTx(ctx, func(qtx *db.Queries) error {
		// Agent row first, as on every enqueue path; holding it also
		// serializes two comments racing to start the same agent's run.
		if _, err := qtx.GetAgentForClaimUpdate(ctx, agent.ID); err != nil {
			return fmt.Errorf("lock agent: %w", err)
		}
		queued, err := qtx.GetQueuedDocThreadTaskForUpdate(ctx, db.GetQueuedDocThreadTaskForUpdateParams{
			DocID: doc.ID, DocThreadID: threadID, AgentID: agent.ID,
		})
		if err == nil {
			task, err = qtx.MergeDocCommentIntoQueuedTask(ctx, db.MergeDocCommentIntoQueuedTaskParams{
				ID:                   queued.ID,
				DocCommentID:         comment.ID,
				TriggerSummary:       summary,
				OriginatorUserID:     attr.UserID,
				AccountableUserID:    attr.AccountableUserID,
				OriginatorSource:     attrSource,
				DelegatedFromTaskID:  attrDelegatedFrom,
				TriggerEvidenceKind:  attrEvidenceKind,
				TriggerEvidenceRefID: attrEvidenceRef,
				RuntimeMcpOverlay:    overlay.Overlay,
				RuntimeConnectedApps: overlay.ConnectedApps,
			})
			merged = err == nil
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("find queued doc task: %w", err)
		}
		task, err = qtx.CreateDocCommentTaskWithTier(ctx, db.CreateDocCommentTaskWithTierParams{
			ID:                    dbid.NewV7(),
			AgentID:               agent.ID,
			RuntimeID:             tierRes.runtimeID,
			ModelOverride:         tierRes.modelOverride,
			ThinkingLevelOverride: tierRes.thinkingLevel,
			ServiceTierOverride:   tierRes.serviceTier,
			TierID:                tierRes.tierID,
			TierMemberID:          tierRes.memberID,
			TierParked:            tierParked,
			TierExplicit:          tierExplicit,
			TierQualityFallback:   pgtype.Bool{Bool: tierRes.qualityFallback, Valid: tierRes.qualityFallback},
			TierQualityUnverified: pgtype.Bool{Bool: tierRes.qualityUnverified, Valid: tierRes.qualityUnverified},
			IsWarmResume:          pgtype.Bool{Bool: tierRes.isWarmResume, Valid: tierRes.isWarmResume},
			WarmWaitUntil:         tierRes.warmWaitUntil,
			Priority:              priorityToInt("high"),
			Context:               contextJSON,
			TriggerSummary:        summary,
			DocID:                 doc.ID,
			DocThreadID:           threadID,
			DocCommentID:          comment.ID,
			OriginatorUserID:      attr.UserID,
			AccountableUserID:     attr.AccountableUserID,
			RuntimeMcpOverlay:     overlay.Overlay,
			RuntimeConnectedApps:  overlay.ConnectedApps,
			OriginatorSource:      attrSource,
			DelegatedFromTaskID:   attrDelegatedFrom,
			TriggerEvidenceKind:   attrEvidenceKind,
			TriggerEvidenceRefID:  attrEvidenceRef,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("agent or workspace is gone")
		}
		return err
	})
	if err != nil {
		return db.AgentTaskQueue{}, false, err
	}
	s.RecordHumanDelegation(ctx, attr)
	if merged {
		s.BroadcastTaskCoalesced(ctx, task)
		return task, true, nil
	}
	slog.Info("doc comment task enqueued",
		"task_id", util.UUIDToString(task.ID),
		"agent_id", util.UUIDToString(agent.ID),
		"doc_id", util.UUIDToString(doc.ID),
		"doc_thread_id", util.UUIDToString(threadID),
	)
	s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
	if tierQueuedOnly {
		slog.Info("doc comment task enqueued without capacity: waiting for a tier slot",
			"task_id", util.UUIDToString(task.ID),
			"agent_id", util.UUIDToString(agent.ID),
			"doc_id", util.UUIDToString(doc.ID),
		)
		return task, false, nil
	}
	s.NotifyTaskEnqueued(ctx, task)
	return task, false, nil
}
