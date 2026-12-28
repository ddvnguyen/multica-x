package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	OrchestratorWakeContextType = "mmx_orchestrator_wake"

	WakeKindCheckCondition = "check_condition"
	WakeKindHandoff        = "handoff"
	WakeKindBlocked        = "blocked"
	WakeKindUrgent         = "urgent"

	WakeUrgencyNextTick = "next_tick"
	WakeUrgencyNow      = "now"

	WakeStatusPending    = "pending"
	WakeStatusDelivering = "delivering"
	WakeStatusAcked      = "acked"
	WakeStatusDeferred   = "deferred"
	WakeStatusEscalated  = "escalated"

	WakeActionList     = "list"
	WakeActionAck      = "ack"
	WakeActionDefer    = "defer"
	WakeActionEscalate = "escalate"
)

var (
	ErrOrchestratorNotFound  = errors.New("workspace orchestrator agent not found; configure mmx_orchestrator_config")
	ErrOrchestratorAmbiguous = errors.New("multiple workspace orchestrator agents matched fallback; configure mmx_orchestrator_config")
	ErrWakeInputInvalid      = errors.New("invalid wake_orchestrator input")
	ErrWakeBatchForbidden    = errors.New("only the workspace Orchestrator may manage wake batches")
)

// OrchestratorWakeContext is stored in agent_task_queue.context for direct wake tasks.
type OrchestratorWakeContext struct {
	Type        string `json:"type"`
	WorkspaceID string `json:"workspace_id"`
}

// IsOrchestratorWakeTask reports whether task is a direct mmx_orchestrator_wake task.
func IsOrchestratorWakeTask(taskContext []byte) bool {
	_, ok := ParseOrchestratorWakeWorkspaceID(taskContext)
	return ok
}

// ParseOrchestratorWakeWorkspaceID returns the workspace ID from a direct
// mmx_orchestrator_wake task's context JSONB.
func ParseOrchestratorWakeWorkspaceID(taskContext []byte) (string, bool) {
	if len(taskContext) == 0 {
		return "", false
	}
	var ctx OrchestratorWakeContext
	if json.Unmarshal(taskContext, &ctx) != nil || ctx.Type != OrchestratorWakeContextType {
		return "", false
	}
	return strings.TrimSpace(ctx.WorkspaceID), strings.TrimSpace(ctx.WorkspaceID) != ""
}

// WakeOrchestratorInput is the validated input for EnqueueOrchestratorWake.
type WakeOrchestratorInput struct {
	IssueID       pgtype.UUID
	Kind          string
	Condition     string
	TargetAgentID pgtype.UUID
	TimeoutMin    int
	Urgency       string
	Note          string
	SourceAgentID pgtype.UUID
	SourceTaskID  pgtype.UUID
	OriginatorID  pgtype.UUID
}

// WakeOrchestratorResult summarizes what EnqueueOrchestratorWake did.
type WakeOrchestratorResult struct {
	ItemID        string `json:"item_id"`
	Mode          string `json:"mode"` // supplement | coalesced_queued | buffered_next_tick | enqueued
	Coalesced     bool   `json:"coalesced"`
	Urgency       string `json:"urgency"`
	QueuedTaskID  string `json:"queued_task_id,omitempty"`
	ActiveTaskID  string `json:"active_task_id,omitempty"`
	DeliveryID    string `json:"delivery_id,omitempty"`
	NotifyRuntime pgtype.UUID
	NotifyTask    pgtype.UUID
	CreatedTask   *db.AgentTaskQueue
}

// WakeBatchItem mirrors mmx_orchestrator_wake_batch.
type WakeBatchItem struct {
	ID             string     `json:"id"`
	WorkspaceID    string     `json:"workspace_id"`
	IssueID        string     `json:"issue_id"`
	Kind           string     `json:"kind"`
	Condition      string     `json:"condition"`
	TargetAgentID  string     `json:"target_agent_id,omitempty"`
	TimeoutMin     int        `json:"timeout_min"`
	Urgency        string     `json:"urgency"`
	Note           string     `json:"note"`
	Status         string     `json:"status"`
	CoalesceCount  int        `json:"coalesce_count"`
	DeliveryID     string     `json:"delivery_id,omitempty"`
	SourceAgentID  string     `json:"source_agent_id,omitempty"`
	SourceTaskID   string     `json:"source_task_id,omitempty"`
	NextEligibleAt *time.Time `json:"next_eligible_at,omitempty"`
	DeferReason    string     `json:"defer_reason,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// WakeDelivery represents a claimed mmx_orchestrator_wake_delivery row.
type WakeDelivery struct {
	ID          pgtype.UUID
	WorkspaceID pgtype.UUID
	TaskID      pgtype.UUID
	Channel     string
	Status      string
	PayloadText string
	ItemIDs     []pgtype.UUID
	CreatedAt   time.Time
}

// Validate normalizes defaults and rejects invalid kinds/urgencies/conditions.
func (in *WakeOrchestratorInput) Validate() error {
	if !in.IssueID.Valid {
		return fmt.Errorf("%w: issue is required", ErrWakeInputInvalid)
	}
	in.Kind = strings.TrimSpace(in.Kind)
	switch in.Kind {
	case WakeKindCheckCondition, WakeKindHandoff, WakeKindBlocked, WakeKindUrgent:
	default:
		return fmt.Errorf("%w: kind must be check_condition, handoff, blocked, or urgent", ErrWakeInputInvalid)
	}
	in.Condition = strings.TrimSpace(in.Condition)
	if in.Condition == "" {
		return fmt.Errorf("%w: condition is required", ErrWakeInputInvalid)
	}
	if in.Urgency == "" {
		in.Urgency = WakeUrgencyNextTick
	}
	switch in.Urgency {
	case WakeUrgencyNextTick, WakeUrgencyNow:
	default:
		return fmt.Errorf("%w: urgency must be next_tick or now", ErrWakeInputInvalid)
	}
	if in.TimeoutMin <= 0 {
		in.TimeoutMin = 60
	}
	if in.TimeoutMin > 24*60*7 {
		in.TimeoutMin = 24 * 60 * 7
	}
	return nil
}

// FormatWakeBatchPayload renders a coalesced batch as a single prompt/supplement block.
func FormatWakeBatchPayload(items []WakeBatchItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[ORCHESTRATOR WAKE BATCH] %d item(s)\n", len(items))
	for i, it := range items {
		fmt.Fprintf(&b, "%d. [%s/%s] issue=%s condition=%q coalesce=%d",
			i+1, it.Urgency, it.Kind, it.IssueID, it.Condition, it.CoalesceCount)
		if it.TargetAgentID != "" {
			fmt.Fprintf(&b, " target_agent=%s", it.TargetAgentID)
		}
		if it.TimeoutMin > 0 {
			fmt.Fprintf(&b, " timeout_min=%d", it.TimeoutMin)
		}
		fmt.Fprintf(&b, " id=%s\n", it.ID)
		if n := strings.TrimSpace(it.Note); n != "" {
			fmt.Fprintf(&b, "   note: %s\n", n)
		}
	}
	b.WriteString("Use `orchestrator_wake_batch` (or `multica wake batch <list|ack|defer|escalate>`) to record disposition.")
	return b.String()
}

// ResolveOrchestratorAgentID resolves the workspace's Orchestrator agent ID
// using mmx_orchestrator_config first, then the single non-archived
// name='Orchestrator' AND allow_human_triggered_admin=true fallback.
func ResolveOrchestratorAgentID(ctx context.Context, dbtx db.DBTX, ws pgtype.UUID) (pgtype.UUID, error) {
	var cfgID pgtype.UUID
	err := dbtx.QueryRow(ctx, `SELECT orchestrator_agent_id FROM mmx_orchestrator_config WHERE workspace_id = $1`, ws).Scan(&cfgID)
	if err == nil && cfgID.Valid {
		return cfgID, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, err
	}
	rows, err := dbtx.Query(ctx, `
		SELECT id FROM agent
		WHERE workspace_id = $1
		  AND name = 'Orchestrator'
		  AND allow_human_triggered_admin = true
		  AND archived_at IS NULL
		LIMIT 2
	`, ws)
	if err != nil {
		return pgtype.UUID{}, err
	}
	defer rows.Close()
	var ids []pgtype.UUID
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			return pgtype.UUID{}, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return pgtype.UUID{}, err
	}
	if len(ids) == 0 {
		return pgtype.UUID{}, ErrOrchestratorNotFound
	}
	if len(ids) > 1 {
		return pgtype.UUID{}, ErrOrchestratorAmbiguous
	}
	return ids[0], nil
}

// UpsertOrchestratorConfig stores explicit Orchestrator identity and default urgency for a workspace.
func UpsertOrchestratorConfig(ctx context.Context, dbtx db.DBTX, ws, agentID pgtype.UUID, defaultUrgency string) error {
	if defaultUrgency == "" {
		defaultUrgency = WakeUrgencyNextTick
	}
	if defaultUrgency != WakeUrgencyNextTick && defaultUrgency != WakeUrgencyNow {
		return fmt.Errorf("%w: default_urgency must be next_tick or now", ErrWakeInputInvalid)
	}
	var exists bool
	if err := dbtx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE id = $1 AND workspace_id = $2 AND archived_at IS NULL)`, agentID, ws).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: orchestrator_agent_id not found in workspace", ErrWakeInputInvalid)
	}
	_, err := dbtx.Exec(ctx, `
		INSERT INTO mmx_orchestrator_config (workspace_id, orchestrator_agent_id, default_urgency, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (workspace_id) DO UPDATE SET
			orchestrator_agent_id = EXCLUDED.orchestrator_agent_id,
			default_urgency = EXCLUDED.default_urgency,
			updated_at = now()
	`, ws, agentID, defaultUrgency)
	return err
}

// EnqueueOrchestratorWake serializes a wake request against the workspace
// singleton row in mmx_orchestrator_wake_state (FOR UPDATE), upserts into
// mmx_orchestrator_wake_batch, and chooses one of:
//  1. supplement into running Orchestrator task (0 new queued runs)
//  2. fold into existing queued wake / L1-L2 task (0 new queued runs)
//  3. buffer for next L1 tick (urgency=next_tick, 0 new queued runs)
//  4. enqueue 1 coalesced direct wake task (urgency=now while idle)
func EnqueueOrchestratorWake(ctx context.Context, txStarter TxStarter, ws pgtype.UUID, in WakeOrchestratorInput) (WakeOrchestratorResult, error) {
	var res WakeOrchestratorResult
	if err := in.Validate(); err != nil {
		return res, err
	}
	tx, err := txStarter.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)

	orchAgentID, err := ResolveOrchestratorAgentID(ctx, tx, ws)
	if err != nil {
		return res, err
	}

	// Lock per-workspace singleton row to enforce <= 1 queued wake task.
	if _, err := tx.Exec(ctx, `
		INSERT INTO mmx_orchestrator_wake_state (workspace_id, updated_at)
		VALUES ($1, now())
		ON CONFLICT (workspace_id) DO NOTHING
	`, ws); err != nil {
		return res, err
	}
	var activeQueuedTaskID pgtype.UUID
	if err := tx.QueryRow(ctx, `
		SELECT active_queued_task_id
		FROM mmx_orchestrator_wake_state
		WHERE workspace_id = $1
		FOR UPDATE
	`, ws).Scan(&activeQueuedTaskID); err != nil {
		return res, err
	}
	if err := reconcileStaleDeliveringWakeItemsTx(ctx, tx, ws); err != nil {
		return res, err
	}

	// Upsert deduped by (workspace_id, issue_id, condition) WHERE status IN ('pending','delivering','deferred').
	var itemID pgtype.UUID
	var itemStatus, itemUrgency string
	var coalesceCount int
	err = tx.QueryRow(ctx, `
		INSERT INTO mmx_orchestrator_wake_batch (
			workspace_id, issue_id, kind, condition, target_agent_id,
			timeout_min, urgency, note, status, coalesce_count,
			source_agent_id, source_task_id, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'pending',1,$9,$10,now())
		ON CONFLICT (workspace_id, issue_id, condition)
		WHERE status IN ('pending','delivering','deferred')
		DO UPDATE SET
			kind = EXCLUDED.kind,
			target_agent_id = COALESCE(EXCLUDED.target_agent_id, mmx_orchestrator_wake_batch.target_agent_id),
			timeout_min = EXCLUDED.timeout_min,
			urgency = CASE
				WHEN mmx_orchestrator_wake_batch.urgency = 'now' OR EXCLUDED.urgency = 'now' THEN 'now'
				ELSE 'next_tick'
			END,
			note = CASE WHEN EXCLUDED.note <> '' THEN EXCLUDED.note ELSE mmx_orchestrator_wake_batch.note END,
			status = 'pending',
			delivery_id = NULL,
			next_eligible_at = NULL,
			coalesce_count = mmx_orchestrator_wake_batch.coalesce_count + 1,
			updated_at = now()
		RETURNING id, status, urgency, coalesce_count
	`, ws, in.IssueID, in.Kind, in.Condition, nullableUUID(in.TargetAgentID),
		in.TimeoutMin, in.Urgency, in.Note, nullableUUID(in.SourceAgentID), nullableUUID(in.SourceTaskID),
	).Scan(&itemID, &itemStatus, &itemUrgency, &coalesceCount)
	if err != nil {
		return res, err
	}
	res.ItemID = util.UUIDToString(itemID)
	res.Coalesced = coalesceCount > 1
	res.Urgency = itemUrgency

	// Branch 1: running Orchestrator task with task-supplement-v1 capability.
	var runningTaskID, runningRuntimeID pgtype.UUID
	err = tx.QueryRow(ctx, `
		SELECT t.id, t.runtime_id
		FROM agent_task_queue t
		JOIN task_supplement_capability c ON c.task_id = t.id
		WHERE t.agent_id = $1
		  AND t.status = 'running'
		  AND t.issue_id IS NULL
		  AND t.chat_session_id IS NULL
		  AND (t.autopilot_run_id IS NOT NULL OR t.context->>'type' = $2)
		  AND c.capability = 'task-supplement-v1'
		ORDER BY t.started_at DESC NULLS LAST
		LIMIT 1
	`, orchAgentID, OrchestratorWakeContextType).Scan(&runningTaskID, &runningRuntimeID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return res, err
	}
	if err == nil && runningTaskID.Valid {
		deliveryID, coalescedItems, err := createOrUpdatePendingSupplementDeliveryTx(ctx, tx, ws, runningTaskID)
		if err != nil {
			return res, err
		}
		if coalescedItems > 0 && deliveryID.Valid {
			res.Mode = "supplement"
			res.ActiveTaskID = util.UUIDToString(runningTaskID)
			res.DeliveryID = util.UUIDToString(deliveryID)
			res.NotifyRuntime = runningRuntimeID
			res.NotifyTask = runningTaskID
			if err := tx.Commit(ctx); err != nil {
				return res, err
			}
			return res, nil
		}
	}

	// Branch 2: active queued wake task OR queued/dispatched Orchestrator autopilot/wake task.
	if activeQueuedTaskID.Valid {
		var stillActive bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM agent_task_queue
				WHERE id = $1 AND status IN ('queued','dispatched')
			)
		`, activeQueuedTaskID).Scan(&stillActive); err != nil {
			return res, err
		}
		if stillActive {
			res.Mode = "coalesced_queued"
			res.QueuedTaskID = util.UUIDToString(activeQueuedTaskID)
			return res, tx.Commit(ctx)
		}
		// Clear stale pointer.
		if _, err := tx.Exec(ctx, `UPDATE mmx_orchestrator_wake_state SET active_queued_task_id = NULL, updated_at = now() WHERE workspace_id = $1`, ws); err != nil {
			return res, err
		}
	}
	var existingQueuedTaskID pgtype.UUID
	err = tx.QueryRow(ctx, `
		SELECT id FROM agent_task_queue
		WHERE agent_id = $1
		  AND status IN ('queued','dispatched')
		  AND (autopilot_run_id IS NOT NULL OR context->>'type' = $2)
		ORDER BY created_at ASC
		LIMIT 1
	`, orchAgentID, OrchestratorWakeContextType).Scan(&existingQueuedTaskID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return res, err
	}
	if err == nil && existingQueuedTaskID.Valid {
		res.Mode = "coalesced_queued"
		res.QueuedTaskID = util.UUIDToString(existingQueuedTaskID)
		return res, tx.Commit(ctx)
	}

	// Branch 3: Orchestrator idle.
	if itemUrgency != WakeUrgencyNow {
		res.Mode = "buffered_next_tick"
		return res, tx.Commit(ctx)
	}

	created, err := enqueueDirectOrchestratorWakeTaskTx(ctx, tx, ws, orchAgentID, in.OriginatorID)
	if err != nil {
		return res, err
	}
	res.Mode = "enqueued"
	res.QueuedTaskID = util.UUIDToString(created.ID)
	res.CreatedTask = &created
	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	return res, nil
}

func reconcileStaleDeliveringWakeItemsTx(ctx context.Context, tx pgx.Tx, ws pgtype.UUID) error {
	_, err := tx.Exec(ctx, `
		WITH stale AS (
			UPDATE mmx_orchestrator_wake_delivery d
			SET status = 'failed', failure_reason = COALESCE(d.failure_reason, 'task_ended')
			WHERE d.workspace_id = $1
			  AND d.status IN ('pending','delivering','delivered')
			  AND EXISTS (
			      SELECT 1 FROM agent_task_queue t
			      WHERE t.id = d.task_id AND t.status IN ('failed','cancelled')
			  )
			RETURNING d.item_ids
		)
		UPDATE mmx_orchestrator_wake_batch b
		SET status = 'pending', delivery_id = NULL, updated_at = now()
		WHERE b.workspace_id = $1
		  AND b.status = 'delivering'
		  AND b.id IN (SELECT unnest(item_ids) FROM stale)
	`, ws)
	return err
}

func nullableUUID(u pgtype.UUID) any {
	if !u.Valid {
		return nil
	}
	return u
}

func loadEligiblePendingWakeItemsTx(ctx context.Context, dbtx db.DBTX, ws pgtype.UUID) ([]WakeBatchItem, []pgtype.UUID, error) {
	rows, err := dbtx.Query(ctx, `
		SELECT id, workspace_id, issue_id, kind, condition, target_agent_id,
		       timeout_min, urgency, note, status, coalesce_count, delivery_id,
		       source_agent_id, source_task_id, next_eligible_at, defer_reason,
		       created_at, updated_at
		FROM mmx_orchestrator_wake_batch
		WHERE workspace_id = $1
		  AND (
		    (status = 'pending' AND (next_eligible_at IS NULL OR next_eligible_at <= now()))
		    OR (status = 'deferred' AND next_eligible_at IS NOT NULL AND next_eligible_at <= now())
		  )
		ORDER BY CASE urgency WHEN 'now' THEN 0 ELSE 1 END, created_at ASC
	`, ws)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var items []WakeBatchItem
	var ids []pgtype.UUID
	for rows.Next() {
		it, id, err := scanWakeBatchItem(rows)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, it)
		ids = append(ids, id)
	}
	return items, ids, rows.Err()
}

func scanWakeBatchItem(row pgx.Row) (WakeBatchItem, pgtype.UUID, error) {
	var id, ws, issue, target, delivery, srcAgent, srcTask pgtype.UUID
	var nextElig pgtype.Timestamptz
	var deferReason pgtype.Text
	var it WakeBatchItem
	err := row.Scan(
		&id, &ws, &issue, &it.Kind, &it.Condition, &target,
		&it.TimeoutMin, &it.Urgency, &it.Note, &it.Status, &it.CoalesceCount, &delivery,
		&srcAgent, &srcTask, &nextElig, &deferReason,
		&it.CreatedAt, &it.UpdatedAt,
	)
	if err != nil {
		return it, pgtype.UUID{}, err
	}
	it.ID = util.UUIDToString(id)
	it.WorkspaceID = util.UUIDToString(ws)
	it.IssueID = util.UUIDToString(issue)
	if target.Valid {
		it.TargetAgentID = util.UUIDToString(target)
	}
	if delivery.Valid {
		it.DeliveryID = util.UUIDToString(delivery)
	}
	if srcAgent.Valid {
		it.SourceAgentID = util.UUIDToString(srcAgent)
	}
	if srcTask.Valid {
		it.SourceTaskID = util.UUIDToString(srcTask)
	}
	if nextElig.Valid {
		t := nextElig.Time
		it.NextEligibleAt = &t
	}
	if deferReason.Valid {
		it.DeferReason = deferReason.String
	}
	return it, id, nil
}

func createOrUpdatePendingSupplementDeliveryTx(ctx context.Context, tx pgx.Tx, ws, taskID pgtype.UUID) (pgtype.UUID, int, error) {
	items, ids, err := loadEligiblePendingWakeItemsTx(ctx, tx, ws)
	if err != nil || len(items) == 0 {
		return pgtype.UUID{}, 0, err
	}
	payload := FormatWakeBatchPayload(items)

	// Reuse an existing unclaimed pending supplement delivery if one exists for this task.
	var existingID pgtype.UUID
	var existingItemIDs []pgtype.UUID
	err = tx.QueryRow(ctx, `
		SELECT id, item_ids
		FROM mmx_orchestrator_wake_delivery
		WHERE task_id = $1 AND channel = 'supplement' AND status = 'pending'
		ORDER BY created_at ASC
		LIMIT 1
		FOR UPDATE
	`, taskID).Scan(&existingID, &existingItemIDs)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, 0, err
	}
	var deliveryID pgtype.UUID
	if err == nil && existingID.Valid {
		merged := mergeUUIDSlices(existingItemIDs, ids)
		mergedItems, err := loadWakeItemsByIDsTx(ctx, tx, merged)
		if err != nil {
			return pgtype.UUID{}, 0, err
		}
		payload = FormatWakeBatchPayload(mergedItems)
		if _, err := tx.Exec(ctx, `
			UPDATE mmx_orchestrator_wake_delivery
			SET payload_text = $2, item_ids = $3
			WHERE id = $1
		`, existingID, payload, merged); err != nil {
			return pgtype.UUID{}, 0, err
		}
		deliveryID = existingID
	} else {
		if err := tx.QueryRow(ctx, `
			INSERT INTO mmx_orchestrator_wake_delivery (workspace_id, task_id, channel, status, payload_text, item_ids)
			VALUES ($1, $2, 'supplement', 'pending', $3, $4)
			RETURNING id
		`, ws, taskID, payload, ids).Scan(&deliveryID); err != nil {
			return pgtype.UUID{}, 0, err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE mmx_orchestrator_wake_batch
		SET status = 'delivering', delivery_id = $2, updated_at = now()
		WHERE id = ANY($1)
	`, ids, deliveryID); err != nil {
		return pgtype.UUID{}, 0, err
	}
	return deliveryID, len(ids), nil
}

func loadWakeItemsByIDsTx(ctx context.Context, dbtx db.DBTX, ids []pgtype.UUID) ([]WakeBatchItem, error) {
	rows, err := dbtx.Query(ctx, `
		SELECT id, workspace_id, issue_id, kind, condition, target_agent_id,
		       timeout_min, urgency, note, status, coalesce_count, delivery_id,
		       source_agent_id, source_task_id, next_eligible_at, defer_reason,
		       created_at, updated_at
		FROM mmx_orchestrator_wake_batch
		WHERE id = ANY($1)
		ORDER BY CASE urgency WHEN 'now' THEN 0 ELSE 1 END, created_at ASC
	`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []WakeBatchItem
	for rows.Next() {
		it, _, err := scanWakeBatchItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func mergeUUIDSlices(a, b []pgtype.UUID) []pgtype.UUID {
	seen := make(map[[16]byte]struct{}, len(a)+len(b))
	out := make([]pgtype.UUID, 0, len(a)+len(b))
	for _, u := range append(append([]pgtype.UUID(nil), a...), b...) {
		if !u.Valid {
			continue
		}
		if _, ok := seen[u.Bytes]; ok {
			continue
		}
		seen[u.Bytes] = struct{}{}
		out = append(out, u)
	}
	return out
}

func enqueueDirectOrchestratorWakeTaskTx(ctx context.Context, tx pgx.Tx, ws, orchAgentID, originatorID pgtype.UUID) (db.AgentTaskQueue, error) {
	var created db.AgentTaskQueue
	var runtimeID pgtype.UUID
	var subtype string
	var tierRole pgtype.Text
	if err := tx.QueryRow(ctx, `SELECT runtime_id, subtype, tier_role FROM agent WHERE id = $1`, orchAgentID).Scan(&runtimeID, &subtype, &tierRole); err != nil {
		return created, err
	}
	if !runtimeID.Valid && subtype == "role" && tierRole.Valid && strings.TrimSpace(tierRole.String) != "" {
		roleKey := strings.ToLower(strings.TrimSpace(tierRole.String))
		err := tx.QueryRow(ctx, `
			SELECT COALESCE(mtm.runtime_id, mt.runtime_id)
			FROM model_tier_role mtr
			JOIN model_tier mt ON mt.id = mtr.tier_id
			LEFT JOIN model_tier_member mtm ON mtm.tier_id = mt.id AND mtm.runtime_id IS NOT NULL
			WHERE mtr.workspace_id = $1
			  AND mtr.role = $2
			  AND mtr.auto_pick = true
			  AND mt.enabled = true
			  AND COALESCE(mtm.runtime_id, mt.runtime_id) IS NOT NULL
			ORDER BY mtr.idx ASC, mtm.position ASC NULLS LAST
			LIMIT 1
		`, ws, roleKey).Scan(&runtimeID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return created, err
		}
	}
	if !runtimeID.Valid {
		return created, fmt.Errorf("%w: orchestrator agent has no runtime or resolvable tier member", ErrOrchestratorNotFound)
	}
	ctxBytes, _ := json.Marshal(OrchestratorWakeContext{
		Type:        OrchestratorWakeContextType,
		WorkspaceID: util.UUIDToString(ws),
	})
	err := tx.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, originator_user_id, accountable_user_id, priority, status, context)
		VALUES ($1, $2, $3, $3, 1, 'queued', $4)
		RETURNING id, agent_id, runtime_id, status, priority, context, originator_user_id, created_at
	`, orchAgentID, runtimeID, originatorID, ctxBytes).Scan(
		&created.ID, &created.AgentID, &created.RuntimeID, &created.Status,
		&created.Priority, &created.Context, &created.OriginatorUserID, &created.CreatedAt,
	)
	if err != nil {
		return created, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE mmx_orchestrator_wake_state
		SET active_queued_task_id = $2, updated_at = now()
		WHERE workspace_id = $1
	`, ws, created.ID); err != nil {
		return created, err
	}
	return created, nil
}

// DrainPendingWakeBatchForClaim atomically drains eligible pending wake items
// into a single task_prompt delivery row for the claiming Orchestrator task.
func DrainPendingWakeBatchForClaim(ctx context.Context, txStarter TxStarter, ws, taskID pgtype.UUID) (string, error) {
	tx, err := txStarter.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)

	// Serialize drain with EnqueueOrchestratorWake using the per-workspace lock row.
	if _, err := tx.Exec(ctx, `
		INSERT INTO mmx_orchestrator_wake_state (workspace_id, updated_at)
		VALUES ($1, now())
		ON CONFLICT (workspace_id) DO NOTHING
	`, ws); err != nil {
		return "", err
	}
	var lockedTaskID pgtype.UUID
	if err := tx.QueryRow(ctx, `
		SELECT active_queued_task_id
		FROM mmx_orchestrator_wake_state
		WHERE workspace_id = $1
		FOR UPDATE
	`, ws).Scan(&lockedTaskID); err != nil {
		return "", err
	}
	if err := reconcileStaleDeliveringWakeItemsTx(ctx, tx, ws); err != nil {
		return "", err
	}

	items, ids, err := loadEligiblePendingWakeItemsTx(ctx, tx, ws)
	if err != nil {
		return "", err
	}
	// Always clear active_queued_task_id when this task claims.
	if _, err := tx.Exec(ctx, `
		UPDATE mmx_orchestrator_wake_state
		SET active_queued_task_id = NULL, updated_at = now()
		WHERE workspace_id = $1 AND active_queued_task_id = $2
	`, ws, taskID); err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "", tx.Commit(ctx)
	}
	payload := FormatWakeBatchPayload(items)
	var deliveryID pgtype.UUID
	if err := tx.QueryRow(ctx, `
		INSERT INTO mmx_orchestrator_wake_delivery (workspace_id, task_id, channel, status, payload_text, item_ids, delivered_at)
		VALUES ($1, $2, 'task_prompt', 'delivered', $3, $4, now())
		RETURNING id
	`, ws, taskID, payload, ids).Scan(&deliveryID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE mmx_orchestrator_wake_batch
		SET status = 'delivering', delivery_id = $2, updated_at = now()
		WHERE id = ANY($1)
	`, ids, deliveryID); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return payload, nil
}

// ClaimNextWakeSupplementDelivery atomically claims the oldest pending
// supplement delivery for taskID. Returns nil, nil when none is waiting.
func ClaimNextWakeSupplementDelivery(ctx context.Context, txStarter TxStarter, taskID pgtype.UUID) (*WakeDelivery, error) {
	tx, err := txStarter.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var d WakeDelivery
	err = tx.QueryRow(ctx, `
		UPDATE mmx_orchestrator_wake_delivery
		SET status = 'delivering'
		WHERE id = (
			SELECT id FROM mmx_orchestrator_wake_delivery
			WHERE task_id = $1 AND channel = 'supplement' AND status = 'pending'
			ORDER BY created_at ASC
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, workspace_id, task_id, channel, status, payload_text, item_ids, created_at
	`, taskID).Scan(&d.ID, &d.WorkspaceID, &d.TaskID, &d.Channel, &d.Status, &d.PayloadText, &d.ItemIDs, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &d, nil
}

// AckWakeSupplementDelivery marks a supplement delivery delivered or failed.
// On failure, un-acked items revert to 'pending' so no wake is ever lost.
func AckWakeSupplementDelivery(ctx context.Context, txStarter TxStarter, taskID, deliveryID pgtype.UUID, delivered bool, failureReason string) (bool, error) {
	tx, err := txStarter.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var itemIDs []pgtype.UUID
	if delivered {
		err = tx.QueryRow(ctx, `
			UPDATE mmx_orchestrator_wake_delivery
			SET status = 'delivered', delivered_at = now()
			WHERE id = $1 AND task_id = $2 AND status IN ('pending','delivering')
			RETURNING item_ids
		`, deliveryID, taskID).Scan(&itemIDs)
	} else {
		if failureReason == "" {
			failureReason = "delivery_failed"
		}
		err = tx.QueryRow(ctx, `
			UPDATE mmx_orchestrator_wake_delivery
			SET status = 'failed', failure_reason = $3
			WHERE id = $1 AND task_id = $2 AND status IN ('pending','delivering')
			RETURNING item_ids
		`, deliveryID, taskID, failureReason).Scan(&itemIDs)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !delivered && len(itemIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE mmx_orchestrator_wake_batch
			SET status = 'pending', delivery_id = NULL, updated_at = now()
			WHERE id = ANY($1) AND status = 'delivering'
		`, itemIDs); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// SettleWakeDeliveriesOnTaskEnd handles the terminal race where a task ends
// with un-acked pending/delivering deliveries: marks them failed ('turn_ended'),
// reverts their delivering items to pending, and enqueues 1 coalesced wake run
// if any reverted item has urgency='now' and no Orchestrator task is running/queued.
// When succeeded is false (failed/cancelled), task_prompt deliveries are also reverted.
func SettleWakeDeliveriesOnTaskEnd(ctx context.Context, txStarter TxStarter, ws, taskID, orchAgentID, originatorID pgtype.UUID, succeeded bool) (*db.AgentTaskQueue, error) {
	tx, err := txStarter.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	channels := []string{"supplement"}
	statuses := []string{"pending", "delivering"}
	if !succeeded {
		channels = []string{"supplement", "task_prompt"}
		statuses = []string{"pending", "delivering", "delivered"}
	}
	rows, err := tx.Query(ctx, `
		UPDATE mmx_orchestrator_wake_delivery
		SET status = 'failed', failure_reason = 'turn_ended'
		WHERE task_id = $1 AND channel = ANY($2) AND status = ANY($3)
		RETURNING item_ids
	`, taskID, channels, statuses)
	if err != nil {
		return nil, err
	}
	var revertedIDs []pgtype.UUID
	for rows.Next() {
		var ids []pgtype.UUID
		if err := rows.Scan(&ids); err != nil {
			rows.Close()
			return nil, err
		}
		revertedIDs = mergeUUIDSlices(revertedIDs, ids)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(revertedIDs) == 0 {
		return nil, tx.Commit(ctx)
	}

	var hasUrgent bool
	if err := tx.QueryRow(ctx, `
		WITH reverted AS (
			UPDATE mmx_orchestrator_wake_batch
			SET status = 'pending', delivery_id = NULL, updated_at = now()
			WHERE id = ANY($1) AND status = 'delivering'
			RETURNING urgency
		)
		SELECT EXISTS(SELECT 1 FROM reverted WHERE urgency = 'now')
	`, revertedIDs).Scan(&hasUrgent); err != nil {
		return nil, err
	}

	if !hasUrgent || !ws.Valid || !orchAgentID.Valid {
		return nil, tx.Commit(ctx)
	}

	// Ensure no other Orchestrator task is running or queued before re-enqueueing.
	var busy bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM agent_task_queue
			WHERE agent_id = $1
			  AND id <> $2
			  AND status IN ('queued','dispatched','running')
			  AND (autopilot_run_id IS NOT NULL OR context->>'type' = $3)
		)
	`, orchAgentID, taskID, OrchestratorWakeContextType).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, tx.Commit(ctx)
	}

	created, err := enqueueDirectOrchestratorWakeTaskTx(ctx, tx, ws, orchAgentID, originatorID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &created, nil
}

// ListWakeBatchItems returns wake batch items matching the requested statuses.
func ListWakeBatchItems(ctx context.Context, dbtx db.DBTX, ws pgtype.UUID, statuses []string) ([]WakeBatchItem, error) {
	if len(statuses) == 0 {
		statuses = []string{WakeStatusPending, WakeStatusDelivering, WakeStatusDeferred}
	}
	rows, err := dbtx.Query(ctx, `
		SELECT id, workspace_id, issue_id, kind, condition, target_agent_id,
		       timeout_min, urgency, note, status, coalesce_count, delivery_id,
		       source_agent_id, source_task_id, next_eligible_at, defer_reason,
		       created_at, updated_at
		FROM mmx_orchestrator_wake_batch
		WHERE workspace_id = $1 AND status = ANY($2)
		ORDER BY CASE urgency WHEN 'now' THEN 0 ELSE 1 END, created_at ASC
		LIMIT 200
	`, ws, statuses)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []WakeBatchItem
	for rows.Next() {
		it, _, err := scanWakeBatchItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// ApplyWakeBatchAction applies ack, defer, or escalate to itemIDs in workspace ws.
func ApplyWakeBatchAction(ctx context.Context, dbtx db.DBTX, ws pgtype.UUID, action string, itemIDs []pgtype.UUID, deferMinutes int, note string) (int64, error) {
	if len(itemIDs) == 0 {
		return 0, fmt.Errorf("%w: item_ids is required", ErrWakeInputInvalid)
	}
	switch action {
	case WakeActionAck:
		tag, err := dbtx.Exec(ctx, `
			UPDATE mmx_orchestrator_wake_batch
			SET status = 'acked', updated_at = now()
			WHERE workspace_id = $1 AND id = ANY($2) AND status IN ('pending','delivering','deferred')
		`, ws, itemIDs)
		return tag.RowsAffected(), err
	case WakeActionDefer:
		if deferMinutes <= 0 {
			deferMinutes = 60
		}
		if deferMinutes > 24*60*7 {
			deferMinutes = 24 * 60 * 7
		}
		tag, err := dbtx.Exec(ctx, `
			UPDATE mmx_orchestrator_wake_batch
			SET status = 'deferred',
			    next_eligible_at = now() + make_interval(mins => $3),
			    defer_reason = NULLIF($4, ''),
			    delivery_id = NULL,
			    updated_at = now()
			WHERE workspace_id = $1 AND id = ANY($2) AND status IN ('pending','delivering')
		`, ws, itemIDs, deferMinutes, strings.TrimSpace(note))
		return tag.RowsAffected(), err
	case WakeActionEscalate:
		tag, err := dbtx.Exec(ctx, `
			UPDATE mmx_orchestrator_wake_batch
			SET status = 'escalated',
			    defer_reason = NULLIF($3, ''),
			    updated_at = now()
			WHERE workspace_id = $1 AND id = ANY($2) AND status IN ('pending','delivering','deferred')
		`, ws, itemIDs, strings.TrimSpace(note))
		return tag.RowsAffected(), err
	default:
		return 0, fmt.Errorf("%w: unknown action %q", ErrWakeInputInvalid, action)
	}
}
