package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dshsession"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// MmxRunScoreBatchSize caps the rows scored per tick (design §4b).
const MmxRunScoreBatchSize = 50

// MmxRunScoreLookback bounds how far back the worker looks. Only tasks finished
// in this window are scored; older history is never backfilled.
const MmxRunScoreLookback = 24 * time.Hour

// MmxRunScoreSettleDelay holds a cancelled task back until its late usage rows
// have had time to land, so its cost and tokens are counted once, complete.
const MmxRunScoreSettleDelay = 2 * time.Minute

// MmxRunScoreMaxAttempts stops retrying a task whose scoring keeps failing, so
// it cannot occupy batch slots forever and starve newer tasks.
const MmxRunScoreMaxAttempts = 3

// mmxRunScoreAdvisoryKey serializes ticks across replicas via
// pg_try_advisory_xact_lock.
const mmxRunScoreAdvisoryKey int64 = 7279004939370001

// mmxDshReadTimeout bounds each per-task DSH session read so a slow or
// unreachable session hub cannot stall the batch transaction or advisory lock.
const mmxDshReadTimeout = 5 * time.Second

// MmxRunScoreWorker scores finished runs from server-side data only. It makes
// zero LLM calls and never sits on the completion path.
type MmxRunScoreWorker struct {
	Pool          *pgxpool.Pool
	Flags         *featureflag.Service
	Now           func() time.Time
	ReadDshEvents func(ctx context.Context, sessionID, workDir string) ([]dshsession.Event, error)
}

// Tick runs one batch and returns the rows written. Errors on one task are
// logged and skipped; they never abort the batch.
func (w *MmxRunScoreWorker) Tick(ctx context.Context) (int, error) {
	if w.Pool == nil {
		return 0, errors.New("mmx run score worker: nil pool")
	}
	if !featureflags.MmxRunScoringEnabled(ctx, w.Flags) {
		return 0, nil
	}
	now := w.now()
	since := now.Add(-MmxRunScoreLookback)

	tx, err := w.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, mmxRunScoreAdvisoryKey).Scan(&locked); err != nil {
		return 0, fmt.Errorf("advisory lock: %w", err)
	}
	if !locked {
		return 0, nil // another replica holds this tick
	}

	q := db.New(tx)
	cands, err := q.ListMmxRunScoreCandidates(ctx, db.ListMmxRunScoreCandidatesParams{
		Since:        pgtype.Timestamptz{Time: since, Valid: true},
		SettleBefore: pgtype.Timestamptz{Time: now.Add(-MmxRunScoreSettleDelay), Valid: true},
		MaxAttempts:  MmxRunScoreMaxAttempts,
		MaxRows:      MmxRunScoreBatchSize,
	})
	if err != nil {
		return 0, fmt.Errorf("list candidates: %w", err)
	}

	written := 0
	for _, c := range cands {
		// Savepoint per task so one bad row cannot poison the batch.
		sp, err := tx.Begin(ctx)
		if err != nil {
			return written, fmt.Errorf("savepoint: %w", err)
		}
		if err := w.scoreMmxCandidate(ctx, sp, c, now); err != nil {
			_ = sp.Rollback(ctx)
			slog.Warn("mmx run score: task skipped", "task_id", mmxUUIDText(c.TaskID), "error", err)
			// Record the failure on the outer transaction: the savepoint's
			// work was rolled back, the attempt count must survive.
			if ferr := q.RecordMmxRunScoreFailure(ctx, db.RecordMmxRunScoreFailureParams{
				TaskID:    c.TaskID,
				LastError: err.Error(),
			}); ferr != nil {
				slog.Warn("mmx run score: failure record failed", "task_id", mmxUUIDText(c.TaskID), "error", ferr)
			}
			continue
		}
		if err := sp.Commit(ctx); err != nil {
			slog.Warn("mmx run score: commit failed", "task_id", mmxUUIDText(c.TaskID), "error", err)
			continue
		}
		written++
	}
	if err := tx.Commit(ctx); err != nil {
		return written, fmt.Errorf("commit: %w", err)
	}
	return written, nil
}

func (w *MmxRunScoreWorker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Infra patterns are excluded from the harness score (design §3).
var mmxInfraPatterns = []string{
	"429",
	"quota",
	"prompt_policy_refused",
	"connect timeout",
	"connection timed out",
	"daemon restart",
	"daemon_restart",
}

// classifyMmxRun maps a terminal task to an outcome class. An empty outcome
// means "no score" (cancelled runs).
func classifyMmxRun(status, errText, reason string, messageCount int64) (outcome string, infra bool) {
	lower := strings.ToLower(errText + " " + reason)
	switch status {
	case "cancelled":
		return "", false
	case "failed":
		for _, p := range mmxInfraPatterns {
			if strings.Contains(lower, p) {
				return "", true
			}
		}
		if strings.Contains(lower, "lease") {
			return "lease_expired", false
		}
		return "agent_failure", false
	default: // completed
		if messageCount == 0 {
			return "no_op", false
		}
		// clean_pass needs verification evidence that is not sourced in this
		// card, so a completed run with output is partial_progress.
		return "partial_progress", false
	}
}

// mmxIdentity derives the identity checks the server can source (design §2.6).
// turn_end_legal is stored as null: ask, plan, wakeup and PR actions are not all
// visible here. Polling <60m is also unchecked. comment_budget_ok and
// handoff_discipline_ok require an issue_id; without one they stay null.
// handoff_discipline_ok is false on any assignment to the deprecated lead role,
// true/false against intake.expected_handoffs when present, and null otherwise.
// The score uses the design weights of the known checks only (handoff 20,
// comment 10). A run that never started has nothing to judge.
func mmxIdentity(ctx context.Context, tx pgx.Tx, c db.ListMmxRunScoreCandidatesRow, expectedHandoffs pgtype.Int4) ([]byte, pgtype.Int4, error) {
	var score pgtype.Int4
	if !c.StartedAt.Valid || !c.CompletedAt.Valid {
		return nil, score, nil
	}
	var commentOK, handoffOK *bool
	if c.IssueID.Valid {
		var comments, maxLines int64
		if err := tx.QueryRow(ctx, `SELECT COUNT(*),
				COALESCE(MAX(array_length(string_to_array(rtrim(content, E'\n'), E'\n'), 1)), 0)
			FROM comment WHERE issue_id = $1 AND source_task_id = $2 AND author_type = 'agent' AND type = 'comment'`,
			c.IssueID, c.TaskID).Scan(&comments, &maxLines); err != nil {
			return nil, score, fmt.Errorf("identity comment budget: %w", err)
		}
		ok := comments <= 1 && maxLines <= 15
		commentOK = &ok

		var handoffs, leadHandoffs int64
		if err := tx.QueryRow(ctx, `SELECT COUNT(*),
				COUNT(*) FILTER (WHERE COALESCE(NULLIF(target.role, ''), target.tier_role) = 'lead')
			FROM activity_log al
			LEFT JOIN agent target ON target.id = CASE WHEN al.details->>'to_id' ~ '^[0-9a-fA-F-]{36}$'
				THEN (al.details->>'to_id')::uuid END
			WHERE al.issue_id = $1 AND al.action = 'assignee_changed'
			  AND al.actor_type = 'agent' AND al.actor_id = $2
			  AND al.created_at >= $3 AND al.created_at <= $4`,
			c.IssueID, c.AgentID, c.StartedAt, c.CompletedAt).Scan(&handoffs, &leadHandoffs); err != nil {
			return nil, score, fmt.Errorf("identity handoff discipline: %w", err)
		}
		switch {
		case leadHandoffs > 0:
			f := false
			handoffOK = &f
		case expectedHandoffs.Valid:
			within := handoffs <= int64(expectedHandoffs.Int32)
			handoffOK = &within
		}
	}
	var totalWeight, points int32
	if handoffOK != nil {
		totalWeight += 20
		if *handoffOK {
			points += 20
		}
	}
	if commentOK != nil {
		totalWeight += 10
		if *commentOK {
			points += 10
		}
	}
	if totalWeight > 0 {
		score = pgtype.Int4{Int32: points * 100 / totalWeight, Valid: true}
	}
	behavior, err := json.Marshal(map[string]*bool{
		"comment_budget_ok":     commentOK,
		"handoff_discipline_ok": handoffOK,
		"turn_end_legal":        nil,
	})
	if err != nil {
		return nil, score, fmt.Errorf("identity behavior: %w", err)
	}
	return behavior, score, nil
}

// resolveAgentRole prefers the agent's explicit role and falls back to the
// Role-subtype tier_role. Role-subtype agents leave role NULL, so without the
// fallback their run scores collapse to an empty agent_role.
func resolveAgentRole(role, tierRole pgtype.Text) pgtype.Text {
	if role.Valid && role.String != "" {
		return role
	}
	if tierRole.Valid && tierRole.String != "" {
		return tierRole
	}
	return pgtype.Text{}
}

type mmxInitContext struct {
	PrefixSHA   string `json:"prefix_sha256"`
	TotalTokens *int64 `json:"total_tokens"`
	InBand      *bool  `json:"in_band"`
}

func parseMmxInitContext(result []byte) (initHash pgtype.Text, initTokens pgtype.Int8, initBudgetOk pgtype.Bool) {
	if len(result) == 0 {
		return initHash, initTokens, initBudgetOk
	}
	var wrapper struct {
		InitContext json.RawMessage `json:"init_context"`
	}
	if err := json.Unmarshal(result, &wrapper); err != nil || len(wrapper.InitContext) == 0 {
		return initHash, initTokens, initBudgetOk
	}
	var ic mmxInitContext
	if err := json.Unmarshal(wrapper.InitContext, &ic); err != nil {
		return initHash, initTokens, initBudgetOk
	}
	if ic.PrefixSHA != "" {
		initHash = pgtype.Text{String: ic.PrefixSHA, Valid: true}
	}
	if ic.TotalTokens != nil {
		initTokens = pgtype.Int8{Int64: *ic.TotalTokens, Valid: true}
	}
	if ic.InBand != nil {
		initBudgetOk = pgtype.Bool{Bool: *ic.InBand, Valid: true}
	}
	return initHash, initTokens, initBudgetOk
}

func (w *MmxRunScoreWorker) scoreMmxCandidate(ctx context.Context, tx pgx.Tx, c db.ListMmxRunScoreCandidatesRow, now time.Time) error {
	q := db.New(tx)
	tier := ""
	var expectedEffTokens *int64
	var expectedHandoffs pgtype.Int4
	intake, err := q.GetMmxTaskIntakeByIssue(ctx, c.IssueID)
	switch {
	case err == nil:
		tier = textOf(intake.ComplexityTier)
		expectedHandoffs = intake.ExpectedHandoffs
		if intake.ExpectedEffTokens.Valid && intake.ExpectedEffTokens.Int64 > 0 {
			v := intake.ExpectedEffTokens.Int64
			expectedEffTokens = &v
		}
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return fmt.Errorf("intake: %w", err)
	}
	budget, hasBudget := MmxTierBudgetFor(tier)

	var msgs db.GetMmxTaskMessageStatsRow
	if msgs, err = q.GetMmxTaskMessageStats(ctx, c.TaskID); err != nil {
		return fmt.Errorf("message stats: %w", err)
	}

	var dshStats mmxDshTranscriptStats
	useDsh := false
	if msgs.TranscriptMessages == 0 && w.ReadDshEvents != nil {
		if sessionID := strings.TrimSpace(textOf(c.SessionID)); dshsession.ValidateSessionID(sessionID) {
			dshCtx, cancel := context.WithTimeout(ctx, mmxDshReadTimeout)
			events, dshErr := w.ReadDshEvents(dshCtx, sessionID, strings.TrimSpace(textOf(c.WorkDir)))
			cancel()
			if dshErr != nil {
				slog.Debug("mmx run score: dsh transcript fallback unavailable", "task_id", mmxUUIDText(c.TaskID), "session_id", sessionID, "error", dshErr)
			} else if entries := dshsession.Translate(events); len(entries) > 0 {
				dshStats = summarizeDshEntries(entries)
				msgs.TotalMessages = dshStats.TotalMessages
				msgs.TextMessages = dshStats.TextMessages
				msgs.ToolCalls = dshStats.ToolCalls
				msgs.FirstOutputAt = dshStats.FirstOutputAt
				useDsh = true
			}
		}
	}
	outcome, infra := classifyMmxRun(c.Status, textOf(c.Error), textOf(c.FailureReason), msgs.TotalMessages)

	usage, err := q.GetMmxTaskUsageTotals(ctx, c.TaskID)
	if err != nil {
		return fmt.Errorf("usage totals: %w", err)
	}
	steps, err := q.GetMmxTaskStepStats(ctx, c.TaskID)
	if err != nil {
		return fmt.Errorf("step stats: %w", err)
	}
	var toolRows []db.ListMmxTaskToolUseCountsRow
	if !useDsh {
		toolRows, err = q.ListMmxTaskToolUseCounts(ctx, c.TaskID)
		if err != nil {
			return fmt.Errorf("tool counts: %w", err)
		}
	}

	receipt, hasReceipt, err := loadMmxReceipt(ctx, q, c.TaskID)
	if err != nil {
		return err
	}

	// Runtime provider determines whether skill loads are observable in
	// task_message tool-use rows (M-1337).
	provider := ""
	if c.RuntimeID.Valid {
		rt, err := q.GetAgentRuntime(ctx, c.RuntimeID)
		switch {
		case err == nil:
			provider = strings.ToLower(strings.TrimSpace(rt.Provider))
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return fmt.Errorf("runtime: %w", err)
		}
	}

	role := pgtype.Text{}
	if c.AgentID.Valid {
		agent, err := q.GetAgent(ctx, c.AgentID)
		switch {
		case err == nil:
			role = resolveAgentRole(agent.Role, agent.TierRole)
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return fmt.Errorf("agent: %w", err)
		}
	}

	// Timing from agent_task_queue. Active worktime is the run wall clock
	// (no pause tracking exists yet).
	var queueSec, wallSec, ttfoSec, worktimeRatio pgtype.Float8
	if c.DispatchedAt.Valid && c.CreatedAt.Valid {
		queueSec = secondsF8(c.DispatchedAt.Time.Sub(c.CreatedAt.Time))
	}
	if c.StartedAt.Valid && c.CompletedAt.Valid {
		wallSec = secondsF8(c.CompletedAt.Time.Sub(c.StartedAt.Time))
	}
	if !infra && wallSec.Valid && wallSec.Float64 > 0 && hasBudget && budget.WorktimeMin > 0 {
		worktimeRatio = pgtype.Float8{Float64: (wallSec.Float64 / 60.0) / budget.WorktimeMin, Valid: true}
	}
	if c.StartedAt.Valid && msgs.FirstOutputAt.Valid {
		ttfoSec = secondsF8(msgs.FirstOutputAt.Time.Sub(c.StartedAt.Time))
	}

	// Tokens and cost from task_usage.
	var effective *int64
	var cacheHit, costPerCx pgtype.Float8
	var inputTok, outputTok, cacheReadTok, cacheWriteTok pgtype.Int8
	if usage.UsageRows > 0 {
		eff := EffectiveTokens(usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens, usage.CacheWriteTokens)
		effective = &eff
		inputTok = pgtype.Int8{Int64: usage.InputTokens, Valid: true}
		outputTok = pgtype.Int8{Int64: usage.OutputTokens, Valid: true}
		cacheReadTok = pgtype.Int8{Int64: usage.CacheReadTokens, Valid: true}
		cacheWriteTok = pgtype.Int8{Int64: usage.CacheWriteTokens, Valid: true}
		if denom := usage.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens; denom > 0 {
			cacheHit = pgtype.Float8{Float64: float64(usage.CacheReadTokens) / float64(denom), Valid: true}
		}
	}
	cost, costModel, err := mmxSessionCost(ctx, q, c.WorkspaceID, usage)
	if err != nil {
		return err
	}
	if !infra && cost.Valid && hasBudget && budget.Weight > 0 {
		costPerCx = pgtype.Float8{Float64: cost.Float64 / budget.Weight, Valid: true}
	}

	// Model quality Q comes from the highest enabled model_tier row.
	modelID := usage.Model
	var modelQ *float64
	var modelQText pgtype.Text
	if modelID != "" {
		qv, err := q.GetMmxModelQualityByModel(ctx, db.GetMmxModelQualityByModelParams{WorkspaceID: c.WorkspaceID, Model: modelID})
		switch {
		case err == nil && qv.Valid:
			f := float64(qv.Int32)
			modelQ = &f
			modelQText = pgtype.Text{String: strconv.Itoa(int(qv.Int32)), Valid: true}
		case err == nil || errors.Is(err, pgx.ErrNoRows):
		default:
			return fmt.Errorf("model quality: %w", err)
		}
	}

	// Turns and steps from task_step_telemetry. No telemetry = NULL.
	var turnsCount, stepsCount, compactions pgtype.Int4
	var turnsRatio pgtype.Float8
	var turnsPtr *int
	if steps.StepRows > 0 {
		t := int(steps.Turns)
		turnsPtr = &t
		turnsCount = pgtype.Int4{Int32: int32(steps.Turns), Valid: true}
		stepsCount = pgtype.Int4{Int32: int32(steps.StepRows), Valid: true}
		compactions = pgtype.Int4{Int32: int32(steps.Compactions), Valid: true}
		if !infra && hasBudget && steps.Turns > 0 {
			turnsRatio = pgtype.Float8{Float64: float64(budget.Turns) / float64(steps.Turns), Valid: true}
		}
	}

	// Tools and MCP servers come from task_message tool-use rows (or the
	// translated DSH transcript when task_message has no transcript rows).
	// Attached MCP servers remain in context_manifest_json (the receipt).
	// Unobservable providers (freebuff, opencode, unknown) store NULL.
	toolCounts := map[string]int64{}
	mcpSet := map[string]struct{}{}
	if useDsh {
		for tool, calls := range dshStats.ToolCounts {
			toolCounts[tool] = calls
			if s := mcpServerFromTool(tool); s != "" {
				mcpSet[s] = struct{}{}
			}
		}
	} else {
		for _, t := range toolRows {
			toolCounts[t.Tool] = t.Calls
			if s := mcpServerFromTool(t.Tool); s != "" {
				mcpSet[s] = struct{}{}
			}
		}
	}
	var mcpServers []string
	if msgs.TotalMessages > 0 && mmxProviderHasObservableMCPCalls(provider) {
		var mcpInputs [][]byte
		if useDsh {
			mcpInputs = dshStats.CallMCPInputs
		} else {
			mcpInputs, err = listMmxTaskCallMCPToolInputs(ctx, tx, c.TaskID)
			if err != nil {
				return fmt.Errorf("call_mcp_tool inputs: %w", err)
			}
		}
		callMCPServers, mcpMissing := extractMCPServersFromCallMCPToolInputs(mcpInputs)
		for _, s := range callMCPServers {
			mcpSet[s] = struct{}{}
		}
		if !mcpMissing || len(mcpSet) > 0 {
			mcpServers = make([]string, 0, len(mcpSet))
			for s := range mcpSet {
				mcpServers = append(mcpServers, s)
			}
			sort.Strings(mcpServers)
		}
	}
	toolsJSON, err := json.Marshal(toolCounts)
	if err != nil {
		return fmt.Errorf("tools json: %w", err)
	}
	var totalTools pgtype.Int4
	if msgs.TotalMessages > 0 {
		totalTools = pgtype.Int4{Int32: int32(msgs.ToolCalls), Valid: true}
	}

	// Skills and receipt-derived fields are NULL when no receipt exists.
	var skillsInjected pgtype.Int4
	var warm pgtype.Bool
	var manifest []byte
	if hasReceipt {
		n := 0
		for _, s := range receipt.Sources {
			if s.Kind == "skill" {
				n++
			}
		}
		skillsInjected = pgtype.Int4{Int32: int32(n), Valid: true}
		warm = pgtype.Bool{Bool: receipt.ResumedSession, Valid: true}
		manifest = receipt.Raw
	}

	var skillsLoaded pgtype.Int4
	var skillsLoadedNames []string
	var skillUtilRatio pgtype.Float8
	if msgs.TotalMessages > 0 && mmxProviderHasObservableSkillLoads(provider) {
		var toolCalls []mmxSkillToolCall
		if useDsh {
			toolCalls = dshStats.SkillToolCalls
		} else {
			toolCalls, err = listMmxTaskSkillToolCalls(ctx, tx, c.TaskID)
			if err != nil {
				return fmt.Errorf("skill tool calls: %w", err)
			}
		}
		names, missingInput := extractSkillNamesFromToolCallsWithMissing(toolCalls)
		if !missingInput || len(names) > 0 {
			skillsLoadedNames = names
			skillsLoaded = pgtype.Int4{Int32: int32(len(skillsLoadedNames)), Valid: true}
			if skillsInjected.Valid && skillsInjected.Int32 > 0 {
				ratio := clampFloat(float64(len(skillsLoadedNames))/float64(skillsInjected.Int32), 0, 1)
				skillUtilRatio = pgtype.Float8{Float64: ratio, Valid: true}
			}
		}
	}

	identityBehavior, identityScore, err := mmxIdentity(ctx, tx, c, expectedHandoffs)
	if err != nil {
		return err
	}
	var identityVal *float64
	if identityScore.Valid {
		v := float64(identityScore.Int32)
		identityVal = &v
	}

	// Scoring. Components not sourced above stay nil and drop out.
	in := ScoreInput{
		Tier:              tier,
		Outcome:           outcome,
		Infra:             infra,
		ActiveWorktimeSec: secondsOf(wallSec),
		TurnsCount:        turnsPtr,
		ExpectedEffTokens: expectedEffTokens,
		EffectiveTokens:   effective,
		Identity:          identityVal,
		ModelQuality:      modelQ,
	}
	if hasBudget {
		in.ExpectedWorktimeMin = budget.WorktimeMin
		in.ExpectedTurns = budget.Turns
	}
	out := ScoreRun(in)

	outcomeClass := pgtype.Text{}
	switch {
	case infra:
		outcomeClass = pgtype.Text{String: "infra_failure", Valid: true}
	case c.Status == "cancelled":
		outcomeClass = pgtype.Text{String: "cancelled", Valid: true}
	case outcome != "":
		outcomeClass = pgtype.Text{String: outcome, Valid: true}
	}

	initHash, initContextTokens, initBudgetOk := parseMmxInitContext(c.Result)

	params := db.UpsertMmxRunScoreParams{
		TaskID:                c.TaskID,
		IssueID:               c.IssueID,
		WorkspaceID:           c.WorkspaceID,
		AgentID:               c.AgentID,
		AgentRole:             role,
		RuntimeID:             c.RuntimeID,
		ModelID:               textOrNull(modelID),
		ModelQuality:          modelQText,
		WarmSession:           warm,
		ComplexityTier:        textOrNull(tier),
		InitHash:              initHash,
		ContextManifestJson:   manifest,
		QueueWaitSec:          queueSec,
		WallClockSec:          wallSec,
		ActiveWorktimeSec:     wallSec,
		WorktimeRatio:         worktimeRatio,
		TimeToFirstOutputSec:  ttfoSec,
		InputTokens:           inputTok,
		OutputTokens:          outputTok,
		CacheReadTokens:       cacheReadTok,
		CacheWriteTokens:      cacheWriteTok,
		CacheHitRatio:         cacheHit,
		EffectiveTokens:       int8Ptr(effective),
		CostUsdEst:            cost,
		CostModel:             costModel,
		CostPerComplexity:     costPerCx,
		InitContextTokens:     initContextTokens,
		InitBudgetOk:          initBudgetOk,
		TurnsCount:            turnsCount,
		StepsCount:            stepsCount,
		TurnsRatio:            turnsRatio,
		CompactionCount:       compactions,
		ToolsUsedJson:         toolsJSON,
		McpServersUsed:        mcpServers,
		TotalToolCalls:        totalTools,
		SkillsInjected:        skillsInjected,
		SkillsLoaded:          skillsLoaded,
		SkillsLoadedNames:     skillsLoadedNames,
		SkillUtilizationRatio: skillUtilRatio,
		IdentityBehaviorJson:  identityBehavior,
		IdentityScore:         identityScore,
		OutcomeClass:          outcomeClass,
		InfraFailure:          infra,
		RawScore:              intPtrToInt4(out.Raw),
		ExpectedScore:         intPtrToInt4(out.Expected),
		HarnessLift:           intPtrToInt4(out.Lift),
		ModelAdjScore:         intPtrToInt4(out.ModelAdj),
		ModelFit:              textOrNull(out.Fit),
		FastPath:              FastPathFor(tier, infra),
		ScoringVersion:        pgtype.Int4{Int32: MmxScoringVersion, Valid: true},
	}
	if _, err := q.UpsertMmxRunScore(ctx, params); err != nil {
		return fmt.Errorf("upsert run score: %w", err)
	}
	// The upsert writes retro_adjustment NULL and may move the issue's latest
	// row, so the cumulative retro value is re-placed after every upsert. A
	// retro event that arrived before this row existed is picked up here.
	if err := q.RecomputeMmxRetroAdjustment(ctx, c.IssueID); err != nil {
		return fmt.Errorf("recompute retro adjustment: %w", err)
	}
	return nil
}

// mmxSessionCost prices a run with the cost regime of the model's tier
// (model_tier.cost_model / cost_config). Only token_quota is sourced here:
// hour_quota and local_power need lease or host telemetry this worker does not
// read, so their cost stays NULL while the regime is still recorded. A
// token_quota tier with no price configured also yields NULL, never 0.
// costModel is the tier regime, never the model name.
func mmxSessionCost(ctx context.Context, q *db.Queries, wsID pgtype.UUID, usage db.GetMmxTaskUsageTotalsRow) (pgtype.Float8, pgtype.Text, error) {
	var cost pgtype.Float8
	var costModel pgtype.Text
	if usage.UsageRows == 0 || usage.Model == "" {
		return cost, costModel, nil
	}
	pricing, err := q.GetMmxModelPricingByModel(ctx, db.GetMmxModelPricingByModelParams{
		WorkspaceID: wsID,
		Model:       usage.Model,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return cost, costModel, nil
	}
	if err != nil {
		return cost, costModel, fmt.Errorf("model pricing: %w", err)
	}
	regime := CostModelFromTier(pricing.CostModel)
	costModel = pgtype.Text{String: regime, Valid: true}
	if regime != CostModelTokenQuota {
		return cost, costModel, nil
	}
	p := TokenPricingFromConfig(ParseCostConfig(pricing.CostConfig))
	if p.InputPer1MUso <= 0 && p.OutputPer1MUso <= 0 && p.CacheReadPer1MUso <= 0 && p.CacheWritePer1MUso <= 0 {
		return cost, costModel, nil
	}
	br := ComputeSessionCost(regime, pricing.CostConfig, Usage{
		InputTokens:      usage.InputTokens,
		OutputTokens:     usage.OutputTokens,
		CacheReadTokens:  usage.CacheReadTokens,
		CacheWriteTokens: usage.CacheWriteTokens,
	}, 0, nil, nil)
	cost = pgtype.Float8{Float64: br.EstimatedUSD, Valid: true}
	return cost, costModel, nil
}

type mmxReceiptView struct {
	ResumedSession bool     `json:"resumed_session"`
	MCPServers     []string `json:"mcp_servers"`
	Sources        []struct {
		Kind string `json:"kind"`
	} `json:"sources"`
	Raw []byte `json:"-"`
}

func loadMmxReceipt(ctx context.Context, q *db.Queries, taskID pgtype.UUID) (mmxReceiptView, bool, error) {
	row, err := q.GetTaskContextReceipt(ctx, taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return mmxReceiptView{}, false, nil
	}
	if err != nil {
		return mmxReceiptView{}, false, fmt.Errorf("receipt: %w", err)
	}
	var v mmxReceiptView
	if err := json.Unmarshal(row.Receipt, &v); err != nil {
		return mmxReceiptView{}, false, nil // malformed receipt = not sourced
	}
	v.Raw = row.Receipt
	return v, true, nil
}

type mmxDshTranscriptStats struct {
	TotalMessages  int64
	TextMessages   int64
	ToolCalls      int64
	FirstOutputAt  pgtype.Timestamptz
	ToolCounts     map[string]int64
	SkillToolCalls []mmxSkillToolCall
	CallMCPInputs  [][]byte
}

// summarizeDshEntries derives message, first-output, tool, and skill stats
// from translated DSH transcript entries, mirroring the task_message queries.
func summarizeDshEntries(entries []dshsession.Entry) mmxDshTranscriptStats {
	stats := mmxDshTranscriptStats{
		TotalMessages: int64(len(entries)),
		ToolCounts:    make(map[string]int64),
	}
	for _, e := range entries {
		switch e.Type {
		case "text":
			stats.TextMessages++
			recordFirstOutputAt(&stats.FirstOutputAt, e.CreatedAt)
		case "thinking":
			recordFirstOutputAt(&stats.FirstOutputAt, e.CreatedAt)
		case "tool_use":
			stats.ToolCalls++
			stats.ToolCounts[e.Tool]++
			recordFirstOutputAt(&stats.FirstOutputAt, e.CreatedAt)
			if isMmxSkillCandidateTool(e.Tool) {
				stats.SkillToolCalls = append(stats.SkillToolCalls, mmxSkillToolCall{
					Tool:  e.Tool,
					Input: []byte(e.Input),
				})
			}
			if e.Tool == "call_mcp_tool" {
				stats.CallMCPInputs = append(stats.CallMCPInputs, []byte(e.Input))
			}
		}
	}
	return stats
}

func recordFirstOutputAt(dst *pgtype.Timestamptz, epochMilli int64) {
	if epochMilli <= 0 {
		return
	}
	ts := time.UnixMilli(epochMilli).UTC()
	if !dst.Valid || ts.Before(dst.Time) {
		*dst = pgtype.Timestamptz{Time: ts, Valid: true}
	}
}

func isMmxSkillCandidateTool(tool string) bool {
	if strings.EqualFold(tool, "skill") {
		return true
	}
	switch tool {
	case "Bash", "bash", "run_command", "shell", "run_terminal_command",
		"Read", "read", "read_file", "read_files", "view_file", "ReadFile", "View":
		return true
	default:
		return false
	}
}

// mmxProviderHasObservableSkillLoads reports whether task_message tool-use
// rows for the given runtime provider can observe skill loads (M-1337).
// Verified providers:
//   - claude:      Skill tool, Bash (`multica skill catalog load`), Read (`.../SKILL.md`)
//   - codebuddy:   Skill tool, Bash (`multica skill catalog load`), Read (`.../SKILL.md`)
//   - dsh:         skill tool, bash (`multica skill catalog load`), read/read_file (`.../SKILL.md`)
//   - antigravity: run_command (`multica skill catalog load`), read_file (`.../SKILL.md`)
//   - opencode:    bash (`multica skill catalog load`), read (`.../SKILL.md`)
//   - codebuddy:   also emits `run_terminal_command` (`command`) and `read_files` (`paths[].path`)
//
// Unobservable / excluded:
//   - freebuff:    native freebuff only emits MessageText/MessageThinking (no MessageToolUse)
//   - "":          unknown runtime provider
func mmxProviderHasObservableSkillLoads(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "claude", "codebuddy", "dsh", "antigravity", "opencode":
		return true
	default:
		return false
	}
}

// mmxProviderHasObservableMCPCalls reports whether task_message tool-use rows
// for the given runtime provider have verified MCP server attribution (M-1337).
//   - claude, codebuddy, dsh: `mcp__<server>__<tool>` / `mcp:<server>:<tool>`
//   - antigravity:            `call_mcp_tool` input `ServerName`
//
// Unobservable / unverified (store NULL):
//   - freebuff: native freebuff emits no MessageToolUse
//   - opencode: MCP tool naming not yet verified on live runs
//   - "":       unknown runtime provider
func mmxProviderHasObservableMCPCalls(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "claude", "codebuddy", "dsh", "antigravity":
		return true
	default:
		return false
	}
}

type mmxSkillToolCall struct {
	Tool  string
	Input []byte
}

func listMmxTaskSkillToolCalls(ctx context.Context, tx pgx.Tx, taskID pgtype.UUID) ([]mmxSkillToolCall, error) {
	rows, err := tx.Query(ctx, `
		SELECT COALESCE(tool, '')::text, input
		FROM task_message
		WHERE task_id = $1
		  AND type = 'tool_use'
		  AND (LOWER(tool) = 'skill' OR tool IN ('Bash', 'bash', 'run_command', 'shell', 'run_terminal_command', 'Read', 'read', 'read_file', 'read_files', 'view_file', 'ReadFile', 'View'))
		ORDER BY seq ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []mmxSkillToolCall
	for rows.Next() {
		var tc mmxSkillToolCall
		if err := rows.Scan(&tc.Tool, &tc.Input); err != nil {
			return nil, err
		}
		out = append(out, tc)
	}
	return out, rows.Err()
}

func listMmxTaskCallMCPToolInputs(ctx context.Context, tx pgx.Tx, taskID pgtype.UUID) ([][]byte, error) {
	rows, err := tx.Query(ctx, `
		SELECT input
		FROM task_message
		WHERE task_id = $1
		  AND type = 'tool_use'
		  AND tool = 'call_mcp_tool'
		ORDER BY seq ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

func isEmptyJSONInput(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}"))
}

// extractMCPServersFromCallMCPToolInputs returns sorted, deduplicated server
// names from Antigravity `call_mcp_tool` inputs and reports whether any row
// had an empty/missing input.
func extractMCPServersFromCallMCPToolInputs(inputs [][]byte) ([]string, bool) {
	seen := make(map[string]struct{}, len(inputs))
	missing := false
	for _, raw := range inputs {
		if isEmptyJSONInput(raw) {
			missing = true
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil || len(m) == 0 {
			missing = true
			continue
		}
		for _, key := range []string{"ServerName", "server_name", "server"} {
			if v, ok := m[key].(string); ok {
				if s := strings.TrimSpace(v); s != "" {
					seen[s] = struct{}{}
					break
				}
			}
		}
	}
	servers := make([]string, 0, len(seen))
	for s := range seen {
		servers = append(servers, s)
	}
	sort.Strings(servers)
	return servers, missing
}

var skillCatalogLoadRe = regexp.MustCompile(`\bskill\s+catalog\s+load\s+(?:--[a-z-]+\s+)*['"]?([A-Za-z0-9._-]+)['"]?`)

// extractSkillNamesFromToolCalls returns sorted, deduplicated skill names from
// Skill/skill tool calls, shell `skill catalog load <name>` commands, and
// direct reads of `<skill-name>/SKILL.md` files. Always returns a non-nil slice.
func extractSkillNamesFromToolCalls(calls []mmxSkillToolCall) []string {
	names, _ := extractSkillNamesFromToolCallsWithMissing(calls)
	return names
}

// extractSkillNamesFromToolCallsWithMissing also reports whether any candidate
// tool-use row had an empty or missing input payload (e.g. antigravity rows
// with `{}` or NULL input), so callers can store NULL instead of 0 when no
// load was found.
func extractSkillNamesFromToolCallsWithMissing(calls []mmxSkillToolCall) ([]string, bool) {
	seen := make(map[string]struct{}, len(calls))
	missing := false
	for _, tc := range calls {
		if isEmptyJSONInput(tc.Input) {
			missing = true
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(tc.Input, &m); err != nil || len(m) == 0 {
			missing = true
			continue
		}
		if strings.EqualFold(tc.Tool, "skill") {
			if name := skillNameFromInput(m); name != "" {
				seen[name] = struct{}{}
			}
			continue
		}
		switch tc.Tool {
		case "Bash", "bash", "run_command", "shell", "run_terminal_command":
			for _, key := range []string{"command", "CommandLine", "cmd"} {
				if cmd, ok := m[key].(string); ok && cmd != "" {
					for _, match := range skillCatalogLoadRe.FindAllStringSubmatch(cmd, -1) {
						if name := strings.TrimSpace(match[1]); name != "" && !strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "<") {
							seen[name] = struct{}{}
						}
					}
				}
			}
		case "Read", "read", "read_file", "view_file", "ReadFile", "View":
			for _, key := range []string{"file_path", "path", "Path", "filePath"} {
				if p, ok := m[key].(string); ok && p != "" {
					if name := skillNameFromPath(p); name != "" {
						seen[name] = struct{}{}
					}
				}
			}
		case "read_files":
			if items, ok := m["paths"].([]any); ok {
				for _, item := range items {
					switch v := item.(type) {
					case string:
						if name := skillNameFromPath(v); name != "" {
							seen[name] = struct{}{}
						}
					case map[string]any:
						if p, ok := v["path"].(string); ok && p != "" {
							if name := skillNameFromPath(p); name != "" {
								seen[name] = struct{}{}
							}
						}
					}
				}
			}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, missing
}

func skillNameFromPath(p string) string {
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
	if path.Base(clean) != "SKILL.md" {
		return ""
	}
	dir := path.Base(path.Dir(clean))
	if dir == "." || dir == "/" || dir == "" {
		return ""
	}
	return dir
}

// extractSkillNamesFromInputs returns sorted, deduplicated skill names from
// Skill tool-use JSONB inputs using the same key priority as wecom.skillFragment.
func extractSkillNamesFromInputs(inputs [][]byte) []string {
	calls := make([]mmxSkillToolCall, len(inputs))
	for i, raw := range inputs {
		calls[i] = mmxSkillToolCall{Tool: "Skill", Input: raw}
	}
	return extractSkillNamesFromToolCalls(calls)
}

func skillNameFromInput(input map[string]any) string {
	for _, key := range []string{"skill", "name", "command", "id"} {
		v, _ := input[key].(string)
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// mcpServerFromTool extracts the server from "mcp__<server>__<tool>" or
// "mcp:<server>:<tool>" tool names. Other tools return "".
func mcpServerFromTool(tool string) string {
	if rest, ok := strings.CutPrefix(tool, "mcp__"); ok {
		if i := strings.Index(rest, "__"); i > 0 {
			return rest[:i]
		}
	}
	if rest, ok := strings.CutPrefix(tool, "mcp:"); ok {
		if i := strings.Index(rest, ":"); i > 0 {
			return rest[:i]
		}
	}
	return ""
}

func secondsF8(d time.Duration) pgtype.Float8 {
	return pgtype.Float8{Float64: math.Round(d.Seconds()*1000) / 1000, Valid: d >= 0}
}

func secondsOf(f pgtype.Float8) float64 {
	if !f.Valid {
		return 0
	}
	return f.Float64
}

func textOf(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return t.String
}

func textOrNull(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}

func int8Ptr(v *int64) pgtype.Int8 {
	if v == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}

func intPtrToInt4(v *int) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: int32(*v), Valid: true}
}

func mmxUUIDText(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", id.Bytes[0:4], id.Bytes[4:6], id.Bytes[6:8], id.Bytes[8:10], id.Bytes[10:16])
}
