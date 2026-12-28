package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

const (
	AutopilotOverrideInherit = "inherit"
	AutopilotOverrideShared  = "shared"
	AutopilotOverrideFresh   = "fresh"

	OrchestratorSessionGroup = "orchestrator"
)

// AutopilotSessionOverride mirrors mmx_autopilot_session_override.
type AutopilotSessionOverride struct {
	AutopilotID  pgtype.UUID
	WorkspaceID  pgtype.UUID
	Mode         string
	SessionGroup string
}

// AutopilotSessionState mirrors mmx_autopilot_session_state.
type AutopilotSessionState struct {
	WorkspaceID       pgtype.UUID
	AgentID           pgtype.UUID
	SessionKey        string
	SessionID         string
	RuntimeID         pgtype.UUID
	WorkDir           string
	PriorModel        string
	ReuseCount        int
	LastContextTokens int64
	LastEndedAt       time.Time
	LastTaskID        pgtype.UUID
	LastStatus        string
	LastFailureReason string
	PromptFingerprint string
}

// AutopilotSessionEvalInput holds the runtime inputs for EvaluateAutopilotSessionReuse.
type AutopilotSessionEvalInput struct {
	Now                time.Time
	Policy             sessionpolicy.Policy
	OverrideMode       string
	ForceFresh         bool
	RuntimeID          pgtype.UUID
	Model              string
	ContextWindow      int64
	CurrentFingerprint string
	Provider           string
}

// AutopilotSessionDecision is the outcome of evaluating autopilot session reuse.
type AutopilotSessionDecision struct {
	Reuse             bool
	Reason            string
	SessionKey        string
	PromptFingerprint string
	PriorSessionID    string
	PriorWorkDir      string
	PriorModel        string
	PriorEndedAt      time.Time
	PriorContextToks  int64
	ContextCeilingCap int64
}

// ResolveAutopilotSessionKey computes the session_key for a run_only autopilot
// task or an mmx_orchestrator_wake task. Empty key means "always fresh".
func ResolveAutopilotSessionKey(autopilotID pgtype.UUID, isWakeTask bool, override *AutopilotSessionOverride) string {
	if override != nil {
		switch strings.TrimSpace(override.Mode) {
		case AutopilotOverrideFresh:
			return ""
		case AutopilotOverrideShared:
			if g := strings.TrimSpace(override.SessionGroup); g != "" {
				return "group:" + g
			}
		}
	}
	if isWakeTask {
		return "group:" + OrchestratorSessionGroup
	}
	if autopilotID.Valid {
		return "autopilot:" + util.UUIDToString(autopilotID)
	}
	return ""
}

// AutopilotContextWindow returns the context window to compute context_pct_rotate against.
func AutopilotContextWindow(provider, model string, catalogWindow int64) int64 {
	if catalogWindow > 0 {
		return catalogWindow
	}
	base := sessionpolicy.ModelDefaultContextCeiling(provider, model, 0)
	if base <= 0 {
		return sessionpolicy.DefaultContextCeilingTokens
	}
	// ModelDefaultContextCeiling returns 85% of the family window.
	return base * 100 / 85
}

// EvaluateAutopilotSessionReuse checks all 5 mandatory M-1208 rotation triggers
// against a persisted state row. Pure function for direct unit testing.
func EvaluateAutopilotSessionReuse(state *AutopilotSessionState, in AutopilotSessionEvalInput) AutopilotSessionDecision {
	window := AutopilotContextWindow(in.Provider, in.Model, in.ContextWindow)
	pctRotate := in.Policy.ContextPctRotateResolved()
	ceilingCap := window * int64(pctRotate) / 100
	if ceilingCap <= 0 {
		ceilingCap = sessionpolicy.DefaultContextCeilingTokens
	}
	out := AutopilotSessionDecision{
		PromptFingerprint: in.CurrentFingerprint,
		ContextCeilingCap: ceilingCap,
	}

	// Trigger 5: explicit fresh override.
	if in.ForceFresh || strings.TrimSpace(in.OverrideMode) == AutopilotOverrideFresh {
		out.Reason = "fresh_override"
		return out
	}
	if state == nil || strings.TrimSpace(state.SessionID) == "" {
		out.Reason = "no_prior_session"
		return out
	}
	// Runtime match required.
	if state.RuntimeID != in.RuntimeID {
		out.Reason = "runtime_mismatch"
		return out
	}
	// Canonical model match when both are known.
	wantModel := sessionpolicy.CanonicalModelID(in.Model)
	priorModel := sessionpolicy.CanonicalModelID(state.PriorModel)
	if wantModel != "" && priorModel != "" && wantModel != priorModel {
		out.Reason = "model_mismatch"
		return out
	}
	// Trigger 3: prior unhealthy outcome (failure, timeout, lease expiry, tool/grammar error).
	if strings.TrimSpace(state.LastStatus) != "completed" || strings.TrimSpace(state.LastFailureReason) != "" {
		out.Reason = "prior_unhealthy_outcome"
		return out
	}
	// Trigger 2: idle gap exceeds resume_max_idle_minutes.
	maxIdle := in.Policy.ResumeMaxIdle()
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if maxIdle <= 0 || now.Sub(state.LastEndedAt) > maxIdle {
		out.Reason = "idle_timeout"
		return out
	}
	// Trigger 1: context ceiling or max reuse turns.
	if state.LastContextTokens >= ceilingCap {
		out.Reason = "context_pct_rotate"
		return out
	}
	maxTurns := in.Policy.MaxReuseTurnsResolved()
	if maxTurns > 0 && state.ReuseCount >= maxTurns {
		out.Reason = "max_reuse_turns"
		return out
	}
	// Trigger 4: prompt/skill fingerprint drift.
	if in.CurrentFingerprint != "" && state.PromptFingerprint != "" && in.CurrentFingerprint != state.PromptFingerprint {
		out.Reason = "prompt_fingerprint_changed"
		return out
	}

	out.Reuse = true
	out.Reason = "warm_reuse"
	out.PriorSessionID = state.SessionID
	out.PriorWorkDir = state.WorkDir
	out.PriorModel = state.PriorModel
	out.PriorEndedAt = state.LastEndedAt
	out.PriorContextToks = state.LastContextTokens
	return out
}

// ComputeAutopilotPromptFingerprint hashes autopilot description, agent
// instructions, and sorted active skill id+updated_at revisions in one query.
func ComputeAutopilotPromptFingerprint(ctx context.Context, dbtx db.DBTX, autopilotID, agentID pgtype.UUID) (string, error) {
	if dbtx == nil {
		return "", nil
	}
	var apDesc, agentInstr string
	if autopilotID.Valid {
		if err := dbtx.QueryRow(ctx, `SELECT COALESCE(description, '') FROM autopilot WHERE id = $1`, autopilotID).Scan(&apDesc); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
	}
	if agentID.Valid {
		if err := dbtx.QueryRow(ctx, `SELECT COALESCE(instructions, '') FROM agent WHERE id = $1`, agentID).Scan(&agentInstr); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
	}
	var skillParts []string
	if agentID.Valid {
		rows, err := dbtx.Query(ctx, `
			SELECT s.id::text, EXTRACT(EPOCH FROM s.updated_at)::bigint::text
			FROM agent_skill ags
			JOIN skill s ON s.id = ags.skill_id
			WHERE ags.agent_id = $1
			ORDER BY s.id ASC
		`, agentID)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		for rows.Next() {
			var id, rev string
			if err := rows.Scan(&id, &rev); err != nil {
				return "", err
			}
			skillParts = append(skillParts, id+":"+rev)
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
	}
	h := sha256.New()
	h.Write([]byte("ap:"))
	h.Write([]byte(apDesc))
	h.Write([]byte("\nagent:"))
	h.Write([]byte(agentInstr))
	h.Write([]byte("\nskills:"))
	h.Write([]byte(strings.Join(skillParts, ",")))
	return hex.EncodeToString(h.Sum(nil)), nil
}

// GetAutopilotSessionOverride loads the per-autopilot override row, if any.
func GetAutopilotSessionOverride(ctx context.Context, dbtx db.DBTX, autopilotID pgtype.UUID) (*AutopilotSessionOverride, error) {
	if dbtx == nil || !autopilotID.Valid {
		return nil, nil
	}
	var o AutopilotSessionOverride
	err := dbtx.QueryRow(ctx, `
		SELECT autopilot_id, workspace_id, mode, session_group
		FROM mmx_autopilot_session_override
		WHERE autopilot_id = $1
	`, autopilotID).Scan(&o.AutopilotID, &o.WorkspaceID, &o.Mode, &o.SessionGroup)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// UpsertAutopilotSessionOverride sets mode ('inherit'|'shared'|'fresh') and session_group for an autopilot.
func UpsertAutopilotSessionOverride(ctx context.Context, dbtx db.DBTX, o AutopilotSessionOverride) error {
	switch o.Mode {
	case AutopilotOverrideInherit, AutopilotOverrideShared, AutopilotOverrideFresh:
	default:
		return fmt.Errorf("invalid autopilot session override mode %q (want inherit, shared, or fresh)", o.Mode)
	}
	var exists bool
	if err := dbtx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM autopilot WHERE id = $1 AND workspace_id = $2)`, o.AutopilotID, o.WorkspaceID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: autopilot not found in workspace", ErrWakeInputInvalid)
	}
	_, err := dbtx.Exec(ctx, `
		INSERT INTO mmx_autopilot_session_override (autopilot_id, workspace_id, mode, session_group, updated_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (autopilot_id) DO UPDATE SET
			mode = EXCLUDED.mode,
			session_group = EXCLUDED.session_group,
			updated_at = now()
	`, o.AutopilotID, o.WorkspaceID, o.Mode, strings.TrimSpace(o.SessionGroup))
	return err
}

// LoadAutopilotSessionState loads the persisted continuity row for (workspace, agent, session_key).
func LoadAutopilotSessionState(ctx context.Context, dbtx db.DBTX, ws, agentID pgtype.UUID, sessionKey string) (*AutopilotSessionState, error) {
	if dbtx == nil || !ws.Valid || !agentID.Valid || sessionKey == "" {
		return nil, nil
	}
	var s AutopilotSessionState
	err := dbtx.QueryRow(ctx, `
		SELECT workspace_id, agent_id, session_key, session_id, runtime_id, work_dir,
		       prior_model, reuse_count, last_context_tokens, last_ended_at, last_task_id,
		       last_status, last_failure_reason, prompt_fingerprint
		FROM mmx_autopilot_session_state
		WHERE workspace_id = $1 AND agent_id = $2 AND session_key = $3
	`, ws, agentID, sessionKey).Scan(
		&s.WorkspaceID, &s.AgentID, &s.SessionKey, &s.SessionID, &s.RuntimeID, &s.WorkDir,
		&s.PriorModel, &s.ReuseCount, &s.LastContextTokens, &s.LastEndedAt, &s.LastTaskID,
		&s.LastStatus, &s.LastFailureReason, &s.PromptFingerprint,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// RecordAutopilotSessionOutcome upserts mmx_autopilot_session_state after a task
// completes, fails, or is cancelled. Reusing the same session_id increments
// reuse_count; any new session resets reuse_count to 1.
func RecordAutopilotSessionOutcome(ctx context.Context, dbtx db.DBTX, st AutopilotSessionState) error {
	if dbtx == nil || !st.WorkspaceID.Valid || !st.AgentID.Valid || st.SessionKey == "" {
		return nil
	}
	endedAt := st.LastEndedAt
	if endedAt.IsZero() {
		endedAt = time.Now().UTC()
	}
	_, err := dbtx.Exec(ctx, `
		INSERT INTO mmx_autopilot_session_state (
			workspace_id, agent_id, session_key, session_id, runtime_id, work_dir,
			prior_model, reuse_count, last_context_tokens, last_ended_at, last_task_id,
			last_status, last_failure_reason, prompt_fingerprint, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,1,$8,$9,$10,$11,$12,$13,now())
		ON CONFLICT (workspace_id, agent_id, session_key) DO UPDATE SET
			session_id = EXCLUDED.session_id,
			runtime_id = EXCLUDED.runtime_id,
			work_dir = EXCLUDED.work_dir,
			prior_model = EXCLUDED.prior_model,
			reuse_count = CASE
				WHEN mmx_autopilot_session_state.session_id = EXCLUDED.session_id AND EXCLUDED.session_id <> ''
					THEN mmx_autopilot_session_state.reuse_count + 1
				ELSE 1
			END,
			last_context_tokens = EXCLUDED.last_context_tokens,
			last_ended_at = EXCLUDED.last_ended_at,
			last_task_id = EXCLUDED.last_task_id,
			last_status = EXCLUDED.last_status,
			last_failure_reason = EXCLUDED.last_failure_reason,
			prompt_fingerprint = EXCLUDED.prompt_fingerprint,
			updated_at = now()
	`, st.WorkspaceID, st.AgentID, st.SessionKey, st.SessionID, st.RuntimeID, st.WorkDir,
		st.PriorModel, st.LastContextTokens, endedAt, st.LastTaskID,
		st.LastStatus, st.LastFailureReason, st.PromptFingerprint)
	return err
}
