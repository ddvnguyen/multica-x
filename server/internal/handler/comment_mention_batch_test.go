package handler

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

type sqlQueryTracer struct {
	mu      sync.Mutex
	enabled bool
	queries []string
}

func (t *sqlQueryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.mu.Lock()
	if t.enabled {
		t.queries = append(t.queries, data.SQL)
	}
	t.mu.Unlock()
	return ctx
}

func (t *sqlQueryTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t *sqlQueryTracer) Reset() {
	t.mu.Lock()
	t.queries = nil
	t.enabled = true
	t.mu.Unlock()
}

func (t *sqlQueryTracer) Stop() []string {
	t.mu.Lock()
	t.enabled = false
	out := append([]string(nil), t.queries...)
	t.mu.Unlock()
	return out
}

func newTracedHandler(tb testing.TB) (*Handler, *sqlQueryTracer) {
	tb.Helper()
	if testHandler == nil || testPool == nil {
		tb.Skip("database not available")
	}
	tracer := &sqlQueryTracer{}
	cfg := testPool.Config().Copy()
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		tb.Fatalf("create traced pool: %v", err)
	}
	tb.Cleanup(pool.Close)

	q := db.New(pool)
	h := *testHandler
	h.DB = pool
	h.Queries = q
	ts := &service.TaskService{Queries: q}
	if testHandler.TaskService != nil {
		ts.FeatureFlags = testHandler.TaskService.FeatureFlags
		ts.Metrics = testHandler.TaskService.Metrics
	}
	h.TaskService = ts
	return &h, tracer
}

type mixedMentionBenchFixture struct {
	issue        db.Issue
	rootComment  pgtype.UUID
	callerUserID string
	agentIDs     []string
	squadIDs     []string
	presetIDs    []string
	roleID       string
	tierID       string
	tierName     string
	rtID         string
	mentions1    []util.Mention
	mentions5    []util.Mention
	mentions10   []util.Mention
	content10    string
}

func setupMixedMentionFixture(tb testing.TB) mixedMentionBenchFixture {
	tb.Helper()
	if testHandler == nil || testPool == nil {
		tb.Skip("database not available")
	}
	ctx := context.Background()

	var prevSettings []byte
	if err := testPool.QueryRow(ctx, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&prevSettings); err != nil {
		tb.Fatalf("read workspace settings: %v", err)
	}
	tb.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE workspace SET settings = $1 WHERE id = $2`, prevSettings, testWorkspaceID)
	})
	if _, err := testPool.Exec(ctx, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || '{"agent_presets_enabled":true}'::jsonb WHERE id = $1`, testWorkspaceID); err != nil {
		tb.Fatalf("enable agent_presets_enabled: %v", err)
	}

	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.AgentRoleType, featureflag.Rule{Default: true})
	ff := featureflag.NewService(provider)
	prevFlags := testHandler.FeatureFlags
	testHandler.FeatureFlags = ff
	if testHandler.TaskService != nil {
		prevTSFlags := testHandler.TaskService.FeatureFlags
		testHandler.TaskService.FeatureFlags = ff
		tb.Cleanup(func() {
			testHandler.TaskService.FeatureFlags = prevTSFlags
		})
	}
	tb.Cleanup(func() {
		testHandler.FeatureFlags = prevFlags
	})

	// Use a non-owner workspace member as caller so public_to invocation targets
	// are consulted rather than hitting the owner bypass.
	callerUserID := dbfx.User(tb, "batch-mention-caller", fmt.Sprintf("batch-mention-%d@multica.test", time.Now().UnixNano()))
	dbfx.Member(tb, testWorkspaceID, callerUserID, "member")

	rtID := dbfx.Runtime(tb, "batch-mention-rt")

	// Create 10 public_to workspace agents, 10 squads, and 10 presets (sharing a role+tier).
	agentIDs := make([]string, 0, 10)
	for i := range 10 {
		aid := dbfx.Agent(tb, fmt.Sprintf("batch-mention-agent-%d", i), rtID, testutil.Cols{
			"permission_mode": "public_to",
		})
		dbfx.Insert(tb, "agent_invocation_target", testutil.Cols{
			"agent_id":    aid,
			"target_type": "workspace",
			"target_id":   testWorkspaceID,
		})
		agentIDs = append(agentIDs, aid)
	}

	squadIDs := make([]string, 0, 10)
	for i := range 10 {
		leaderID := dbfx.Agent(tb, fmt.Sprintf("batch-mention-leader-%d", i), rtID, testutil.Cols{
			"permission_mode": "public_to",
		})
		dbfx.Insert(tb, "agent_invocation_target", testutil.Cols{
			"agent_id":    leaderID,
			"target_type": "workspace",
			"target_id":   testWorkspaceID,
		})
		sid := dbfx.Insert(tb, "squad", testutil.Cols{
			"workspace_id": testWorkspaceID,
			"name":         fmt.Sprintf("batch-mention-squad-%d-%d", i, time.Now().UnixNano()),
			"leader_id":    leaderID,
			"creator_id":   testUserID,
		})
		squadIDs = append(squadIDs, sid)
	}

	roleID := dbfx.Agent(tb, "batch-mention-role", "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       "engineer",
		"use_tiers":       false,
		"permission_mode": "public_to",
	})
	dbfx.Insert(tb, "agent_invocation_target", testutil.Cols{
		"agent_id":    roleID,
		"target_type": "workspace",
		"target_id":   testWorkspaceID,
	})
	tierName := fmt.Sprintf("batch-tier-%d", time.Now().UnixNano())
	var tierID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO model_tier (workspace_id, name, idx, runtime_id, provider, model, provider_slots, enabled, roles)
		VALUES ($1, $2, 1, $3, 'codebuddy', 'batch-model', 10, true, ARRAY['engineer']::text[])
		RETURNING id::text`, testWorkspaceID, tierName, rtID).Scan(&tierID); err != nil {
		tb.Fatalf("insert model_tier: %v", err)
	}
	dbfx.Cleanup(tb, `DELETE FROM model_tier WHERE id = $1`, tierID)
	if _, err := testPool.Exec(ctx, `INSERT INTO model_tier_role (workspace_id, tier_id, role, idx) VALUES ($1, $2, 'engineer', 0)`, testWorkspaceID, tierID); err != nil {
		tb.Fatalf("insert model_tier_role: %v", err)
	}
	dbfx.Cleanup(tb, `DELETE FROM model_tier_role WHERE tier_id = $1`, tierID)

	presetIDs := make([]string, 0, 10)
	for i := range 10 {
		pid := dbfx.Insert(tb, "agent_preset", testutil.Cols{
			"workspace_id": testWorkspaceID,
			"name":         fmt.Sprintf("batch-preset-%d-%d", i, time.Now().UnixNano()),
			"agent_id":     roleID,
			"tier_id":      tierID,
		})
		presetIDs = append(presetIDs, pid)
	}

	issueID := dbfx.Issue(tb, "batch-mention-issue", testutil.Cols{
		"assignee_type": "squad",
		"assignee_id":   squadIDs[0],
	})
	rootID := dbfx.Comment(tb, issueID, "root comment")
	issue, err := testHandler.Queries.GetIssue(ctx, parseUUID(issueID))
	if err != nil {
		tb.Fatalf("get issue: %v", err)
	}

	// Build 10 mixed mentions: 5 @agent, 3 @squad, 2 @preset.
	mentions10 := []util.Mention{
		{Type: "agent", ID: agentIDs[0], Label: "A0"},
		{Type: "squad", ID: squadIDs[0], Label: "S0"},
		{Type: "preset", ID: presetIDs[0], Label: "P0"},
		{Type: "agent", ID: agentIDs[1], Label: "A1"},
		{Type: "squad", ID: squadIDs[1], Label: "S1"},
		{Type: "agent", ID: agentIDs[2], Label: "A2"},
		{Type: "preset", ID: presetIDs[1], Label: "P1"},
		{Type: "agent", ID: agentIDs[3], Label: "A3"},
		{Type: "squad", ID: squadIDs[2], Label: "S2"},
		{Type: "agent", ID: agentIDs[4], Label: "A4"},
	}

	var parts []string
	for _, m := range mentions10 {
		parts = append(parts, fmt.Sprintf("[@%s](mention://%s/%s)", m.Label, m.Type, m.ID))
	}

	return mixedMentionBenchFixture{
		issue:        issue,
		rootComment:  parseUUID(rootID),
		callerUserID: callerUserID,
		agentIDs:     agentIDs,
		squadIDs:     squadIDs,
		presetIDs:    presetIDs,
		roleID:       roleID,
		tierID:       tierID,
		tierName:     tierName,
		rtID:         rtID,
		mentions1:    mentions10[:1],
		mentions5:    mentions10[:5],
		mentions10:   mentions10,
		content10:    strings.Join(parts, " "),
	}
}

func assertNoPerMentionQueries(t *testing.T, label string, queries []string) {
	t.Helper()
	forbidden := []string{
		"-- name: GetAgentInWorkspace :one",
		"-- name: GetSquadInWorkspace :one",
		"-- name: ListAgentInvocationTargets :many",
		"-- name: GetAgentRuntime :one",
		"-- name: HasPendingTaskForIssueAndAgentInThread :one",
		"-- name: HasPendingTaskForIssueAndAgentExcludingTriggerCommentInThread :one",
	}
	memberLookups := 0
	for _, sql := range queries {
		for _, f := range forbidden {
			if strings.Contains(sql, f) {
				t.Errorf("%s: forbidden per-mention query executed: %s", label, f)
			}
		}
		if strings.Contains(sql, "-- name: GetMemberByUserAndWorkspace :one") {
			memberLookups++
		}
	}
	if memberLookups > 1 {
		t.Errorf("%s: GetMemberByUserAndWorkspace executed %d times, want <= 1", label, memberLookups)
	}
}

// TestResolveMentionedAgentCommentTriggers_ConstantQueryCount asserts that
// resolveMentionedAgentCommentTriggers executes a constant O(1) number of SQL
// queries for 1, 5, and 10 mentions (both homogeneous and mixed @agent/@squad/@preset)
// and fails if any per-mention point query is reintroduced inside the mention loop.
func TestResolveMentionedAgentCommentTriggers_ConstantQueryCount(t *testing.T) {
	fx := setupMixedMentionFixture(t)
	h, tracer := newTracedHandler(t)
	opts := commentTriggerComputeOptions{ThreadCommentID: fx.rootComment}
	ctx := context.Background()

	run := func(label string, mentions []util.Mention) int {
		t.Helper()
		tracer.Reset()
		_, targets := h.resolveMentionedAgentCommentTriggers(ctx, fx.issue, mentions, "member", fx.callerUserID, opts)
		queries := tracer.Stop()
		if len(targets) != len(mentions) {
			t.Fatalf("%s: targets = %d, want %d", label, len(targets), len(mentions))
		}
		for _, tgt := range targets {
			if tgt.ExecAgentID == "" {
				t.Fatalf("%s: target %s:%s unexpectedly blocked (%s/%s)", label, tgt.TargetType, tgt.TargetID, tgt.Status, tgt.ReasonCode)
			}
		}
		assertNoPerMentionQueries(t, label, queries)
		t.Logf("%s: queries=%d", label, len(queries))
		return len(queries)
	}

	// Mixed @agent + @squad + @preset: 1 mention runs only the @agent branch,
	// while 5 and 10 mixed mentions exercise all three branches in the exact same
	// constant query count.
	qMixed1 := run("mixed_1", fx.mentions1)
	qMixed5 := run("mixed_5", fx.mentions5)
	qMixed10 := run("mixed_10", fx.mentions10)
	if qMixed1 > qMixed5 {
		t.Errorf("mixed query count regressed: 1=%d > 5=%d", qMixed1, qMixed5)
	}
	if qMixed5 != qMixed10 {
		t.Errorf("mixed query count grew with mention count: 5=%d, 10=%d", qMixed5, qMixed10)
	}

	// Homogeneous @agent: strictly identical across 1, 5, and 10 mentions.
	agentMentions := make([]util.Mention, 10)
	for i := range 10 {
		agentMentions[i] = util.Mention{Type: "agent", ID: fx.agentIDs[i], Label: fmt.Sprintf("A%d", i)}
	}
	qa1 := run("agent_1", agentMentions[:1])
	qa5 := run("agent_5", agentMentions[:5])
	qa10 := run("agent_10", agentMentions[:10])
	if qa1 != qa5 || qa5 != qa10 {
		t.Errorf("agent query count not constant: 1=%d, 5=%d, 10=%d", qa1, qa5, qa10)
	}

	// Homogeneous @squad: strictly identical across 1, 5, and 10 mentions.
	squadMentions := make([]util.Mention, 10)
	for i := range 10 {
		squadMentions[i] = util.Mention{Type: "squad", ID: fx.squadIDs[i], Label: fmt.Sprintf("S%d", i)}
	}
	qs1 := run("squad_1", squadMentions[:1])
	qs5 := run("squad_5", squadMentions[:5])
	qs10 := run("squad_10", squadMentions[:10])
	if qs1 != qs5 || qs5 != qs10 {
		t.Errorf("squad query count not constant: 1=%d, 5=%d, 10=%d", qs1, qs5, qs10)
	}

	// Homogeneous @preset (sharing role+tier): strictly identical across 1, 5, and 10 mentions.
	presetMentions := make([]util.Mention, 10)
	for i := range 10 {
		presetMentions[i] = util.Mention{Type: "preset", ID: fx.presetIDs[i], Label: fmt.Sprintf("P%d", i)}
	}
	qp1 := run("preset_1", presetMentions[:1])
	qp5 := run("preset_5", presetMentions[:5])
	qp10 := run("preset_10", presetMentions[:10])
	if qp1 != qp5 || qp5 != qp10 {
		t.Errorf("preset query count not constant: 1=%d, 5=%d, 10=%d", qp1, qp5, qp10)
	}
}

type captureWarnHandler struct {
	mu       sync.Mutex
	messages []string
}

func (c *captureWarnHandler) Enabled(context.Context, slog.Level) bool { return true }
func (c *captureWarnHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		c.mu.Lock()
		c.messages = append(c.messages, r.Message)
		c.mu.Unlock()
	}
	return nil
}
func (c *captureWarnHandler) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *captureWarnHandler) WithGroup(string) slog.Handler      { return c }

// TestResolveMentionedAgentCommentTriggers_EdgeCaseParity verifies exact parity
// on security, alias, readiness, guest, A2A originator, and tier-scoped pending
// slot edge cases after batching.
func TestResolveMentionedAgentCommentTriggers_EdgeCaseParity(t *testing.T) {
	fx := setupMixedMentionFixture(t)
	h, tracer := newTracedHandler(t)
	ctx := context.Background()

	// 1. Private agent + archived agent + malformed ID + offline vs blocked runtime.
	privateAgentID := dbfx.Agent(t, "batch-private-agent", fx.rtID, testutil.Cols{
		"permission_mode": "private",
	})
	archivedPublicID := dbfx.Agent(t, "batch-archived-public", fx.rtID, testutil.Cols{
		"permission_mode": "public_to",
		"archived_at":     testutil.Raw("now()"),
	})
	dbfx.Insert(t, "agent_invocation_target", testutil.Cols{
		"agent_id":    archivedPublicID,
		"target_type": "workspace",
		"target_id":   testWorkspaceID,
	})
	archivedPrivateID := dbfx.Agent(t, "batch-archived-private", fx.rtID, testutil.Cols{
		"permission_mode": "private",
		"archived_at":     testutil.Raw("now()"),
	})

	rtOfflineID := dbfx.Runtime(t, "batch-offline-rt", testutil.Cols{"status": "offline"})
	offlineAgentID := dbfx.Agent(t, "batch-offline-agent", rtOfflineID, testutil.Cols{
		"permission_mode": "public_to",
	})
	dbfx.Insert(t, "agent_invocation_target", testutil.Cols{
		"agent_id":    offlineAgentID,
		"target_type": "workspace",
		"target_id":   testWorkspaceID,
	})

	rtBlockedID := dbfx.Runtime(t, "batch-blocked-rt", testutil.Cols{
		"status":   "offline",
		"metadata": `{"offline_reason":{"code":"not_executable","detail":"missing cli"}}`,
	})
	blockedAgentID := dbfx.Agent(t, "batch-blocked-agent", rtBlockedID, testutil.Cols{
		"permission_mode": "public_to",
	})
	dbfx.Insert(t, "agent_invocation_target", testutil.Cols{
		"agent_id":    blockedAgentID,
		"target_type": "workspace",
		"target_id":   testWorkspaceID,
	})

	// Legacy preset aliases: 1 match, 1 match with missing tier, >1 ambiguous matches.
	aliasSingleLegacyID := "11111111-1111-4111-8111-111111111101"
	aliasMissingTierLegacyID := "11111111-1111-4111-8111-111111111102"
	aliasAmbiguousLegacyID := "11111111-1111-4111-8111-111111111103"
	dbfx.Insert(t, "agent_preset", testutil.Cols{
		"workspace_id":    testWorkspaceID,
		"name":            fmt.Sprintf("alias-single-%d", time.Now().UnixNano()),
		"agent_id":        fx.roleID,
		"tier_id":         fx.tierID,
		"legacy_agent_id": aliasSingleLegacyID,
	})
	dbfx.Insert(t, "agent_preset", testutil.Cols{
		"workspace_id":    testWorkspaceID,
		"name":            fmt.Sprintf("alias-missing-tier-%d", time.Now().UnixNano()),
		"agent_id":        fx.roleID,
		"tier_id":         "99999999-9999-4999-8999-999999999999",
		"legacy_agent_id": aliasMissingTierLegacyID,
	})
	for i := range 2 {
		dbfx.Insert(t, "agent_preset", testutil.Cols{
			"workspace_id":    testWorkspaceID,
			"name":            fmt.Sprintf("alias-ambig-%d-%d", i, time.Now().UnixNano()),
			"agent_id":        fx.roleID,
			"tier_id":         fx.tierID,
			"legacy_agent_id": aliasAmbiguousLegacyID,
		})
	}

	mixed := []util.Mention{
		{Type: "agent", ID: "not-a-uuid", Label: "Bad"},
		{Type: "agent", ID: privateAgentID, Label: "Priv"},
		{Type: "agent", ID: archivedPublicID, Label: "ArchPub"},
		{Type: "agent", ID: archivedPrivateID, Label: "ArchPriv"},
		{Type: "agent", ID: offlineAgentID, Label: "Off"},
		{Type: "agent", ID: blockedAgentID, Label: "Blk"},
		{Type: "agent", ID: aliasSingleLegacyID, Label: "Alias1"},
		{Type: "agent", ID: aliasMissingTierLegacyID, Label: "AliasNoTier"},
		{Type: "agent", ID: aliasAmbiguousLegacyID, Label: "AliasMulti"},
	}

	tracer.Reset()
	triggers, targets := h.resolveMentionedAgentCommentTriggers(ctx, fx.issue, mixed, "member", fx.callerUserID, commentTriggerComputeOptions{
		ThreadCommentID: fx.rootComment,
	})
	assertNoPerMentionQueries(t, "edge_cases", tracer.Stop())

	if len(targets) != len(mixed) {
		t.Fatalf("targets = %d, want %d", len(targets), len(mixed))
	}
	wantByID := map[string]struct {
		status DispatchStatus
		reason DispatchReasonCode
		exec   string
	}{
		"not-a-uuid":             {status: DispatchBlocked, reason: ReasonTargetUnavailable},
		privateAgentID:           {status: DispatchBlocked, reason: ReasonInvocationNotAllowed},
		archivedPublicID:         {status: DispatchBlocked, reason: ReasonTargetUnavailable},
		archivedPrivateID:        {status: DispatchBlocked, reason: ReasonInvocationNotAllowed}, // enumeration-safe!
		offlineAgentID:           {exec: offlineAgentID},                                        // offline keeps queueing
		blockedAgentID:           {status: DispatchBlocked, reason: ReasonRuntimeUnusable},
		aliasSingleLegacyID:      {exec: fx.roleID},
		aliasMissingTierLegacyID: {status: DispatchBlocked, reason: ReasonTierUnavailable},
		aliasAmbiguousLegacyID:   {status: DispatchBlocked, reason: ReasonInvocationNotAllowed},
	}
	for i, tgt := range targets {
		if tgt.TargetID != mixed[i].ID {
			t.Errorf("target[%d].TargetID = %q, want %q (order preserved)", i, tgt.TargetID, mixed[i].ID)
		}
		w := wantByID[tgt.TargetID]
		if w.exec != "" {
			if tgt.ExecAgentID != w.exec {
				t.Errorf("target %s ExecAgentID = %q, want %q (status=%s reason=%s)", tgt.TargetID, tgt.ExecAgentID, w.exec, tgt.Status, tgt.ReasonCode)
			}
		} else {
			if tgt.Status != w.status || tgt.ReasonCode != w.reason {
				t.Errorf("target %s = (%s, %s), want (%s, %s)", tgt.TargetID, tgt.Status, tgt.ReasonCode, w.status, w.reason)
			}
		}
		if tgt.TargetID == blockedAgentID && tgt.unusable == nil {
			t.Errorf("blocked runtime target missing durable unusable notice")
		}
	}
	if len(triggers) != 2 {
		t.Fatalf("triggers = %d, want 2 (offlineAgent + aliasSingle)", len(triggers))
	}

	// 2. Guest caller is denied even for public_to workspace agents.
	guestUserID := dbfx.User(t, "batch-guest-caller", fmt.Sprintf("batch-guest-%d@multica.test", time.Now().UnixNano()))
	dbfx.Member(t, testWorkspaceID, guestUserID, "guest")
	gTriggers, gTargets := h.resolveMentionedAgentCommentTriggers(ctx, fx.issue, []util.Mention{
		{Type: "agent", ID: fx.agentIDs[0], Label: "A0"},
	}, "member", guestUserID, commentTriggerComputeOptions{})
	if len(gTriggers) != 0 || len(gTargets) != 1 || gTargets[0].ReasonCode != ReasonInvocationNotAllowed {
		t.Fatalf("guest caller = (triggers=%d, targets=%+v), want denied/invocation_not_allowed", len(gTriggers), gTargets)
	}

	// 3. A2A originator chain with no human originator: public_to workspace allowed,
	// private denied with MUL-6490 warning log.
	warnCap := &captureWarnHandler{}
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(warnCap))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	a2aTriggers, a2aTargets := h.resolveMentionedAgentCommentTriggers(ctx, fx.issue, []util.Mention{
		{Type: "agent", ID: fx.agentIDs[0], Label: "Pub"},
		{Type: "agent", ID: privateAgentID, Label: "Priv"},
	}, "agent", fx.agentIDs[1], commentTriggerComputeOptions{OriginatorUserID: ""})
	if len(a2aTriggers) != 1 || uuidToString(a2aTriggers[0].Agent.ID) != fx.agentIDs[0] {
		t.Fatalf("a2a no-originator triggers = %+v, want only public_to workspace agent", a2aTriggers)
	}
	if len(a2aTargets) != 2 || a2aTargets[1].ReasonCode != ReasonInvocationNotAllowed {
		t.Fatalf("a2a no-originator targets = %+v, want private denied", a2aTargets)
	}
	foundWarn := false
	for _, msg := range warnCap.messages {
		if strings.Contains(msg, "delegation chain carries no human originator") {
			foundWarn = true
			break
		}
	}
	if !foundWarn {
		t.Errorf("expected MUL-6490 warning log on unattributed A2A denial, got %v", warnCap.messages)
	}

	// 4. M-359 tier-scoped pending slots + ExcludeTriggerCommentID.
	tier2Name := fmt.Sprintf("batch-tier2-%d", time.Now().UnixNano())
	var tier2ID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO model_tier (workspace_id, name, idx, runtime_id, provider, model, provider_slots, enabled, roles)
		VALUES ($1, $2, 2, $3, 'codebuddy', 'batch-model-2', 10, true, ARRAY['engineer']::text[])
		RETURNING id::text`, testWorkspaceID, tier2Name, fx.rtID).Scan(&tier2ID); err != nil {
		t.Fatalf("insert second model_tier: %v", err)
	}
	dbfx.Cleanup(t, `DELETE FROM model_tier WHERE id = $1`, tier2ID)
	if _, err := testPool.Exec(ctx, `INSERT INTO model_tier_role (workspace_id, tier_id, role, idx) VALUES ($1, $2, 'engineer', 1)`, testWorkspaceID, tier2ID); err != nil {
		t.Fatalf("insert second model_tier_role: %v", err)
	}
	dbfx.Cleanup(t, `DELETE FROM model_tier_role WHERE tier_id = $1`, tier2ID)

	// Insert a pending task for (roleID, fx.tierID) and a plain pending task for agentIDs[0].
	issueIDStr := uuidToString(fx.issue.ID)
	rootIDStr := uuidToString(fx.rootComment)
	dbfx.Task(t, fx.roleID, testutil.Cols{
		"runtime_id":         fx.rtID,
		"issue_id":           issueIDStr,
		"status":             "queued",
		"trigger_comment_id": rootIDStr,
		"comment_thread_id":  rootIDStr,
		"tier_id":            fx.tierID,
		"tier_explicit":      true,
	})
	dbfx.Task(t, fx.agentIDs[0], testutil.Cols{
		"runtime_id":         fx.rtID,
		"issue_id":           issueIDStr,
		"status":             "queued",
		"trigger_comment_id": rootIDStr,
		"comment_thread_id":  rootIDStr,
	})

	slotMentions := []util.Mention{
		{Type: "agent", ID: fx.agentIDs[0], Label: "A0"},
		{Type: "agent", ID: fx.agentIDs[1], Label: "A1"},
		{Type: "agent", ID: fx.roleID, Label: "Role#" + fx.tierName},
		{Type: "agent", ID: fx.roleID, Label: "Role#" + tier2Name},
	}
	slotTriggers, _ := h.resolveMentionedAgentCommentTriggers(ctx, fx.issue, slotMentions, "member", fx.callerUserID, commentTriggerComputeOptions{
		ThreadCommentID: fx.rootComment,
	})
	if len(slotTriggers) != 4 {
		t.Fatalf("slot triggers = %d, want 4", len(slotTriggers))
	}
	if !slotTriggers[0].AlreadyPending {
		t.Errorf("plain agent[0] AlreadyPending = false, want true")
	}
	if slotTriggers[1].AlreadyPending {
		t.Errorf("plain agent[1] AlreadyPending = true, want false")
	}
	if !slotTriggers[2].AlreadyPending {
		t.Errorf("role#%s AlreadyPending = false, want true", fx.tierName)
	}
	if slotTriggers[3].AlreadyPending {
		t.Errorf("role#%s AlreadyPending = true, want false (sibling tier slot must stay independent)", tier2Name)
	}

	// Excluding rootComment must clear AlreadyPending for tasks triggered by rootComment.
	exclTriggers, _ := h.resolveMentionedAgentCommentTriggers(ctx, fx.issue, slotMentions, "member", fx.callerUserID, commentTriggerComputeOptions{
		ThreadCommentID:         fx.rootComment,
		ExcludeTriggerCommentID: fx.rootComment,
	})
	for i, tr := range exclTriggers {
		if tr.AlreadyPending {
			t.Errorf("excluded trigger[%d] AlreadyPending = true, want false", i)
		}
	}
}

func BenchmarkComputeCommentAgentTriggers_10MixedMentions(b *testing.B) {
	fx := setupMixedMentionFixture(b)
	h, _ := newTracedHandler(b)
	opts := commentTriggerComputeOptions{ThreadCommentID: fx.rootComment}
	ctx := context.Background()

	triggers, targets := h.computeCommentAgentTriggers(ctx, fx.issue, fx.content10, nil, "member", fx.callerUserID, opts)
	if len(triggers) == 0 || len(targets) != 10 {
		b.Fatalf("unexpected warmup result: triggers=%d targets=%d", len(triggers), len(targets))
	}

	b.ResetTimer()
	for b.Loop() {
		h.computeCommentAgentTriggers(ctx, fx.issue, fx.content10, nil, "member", fx.callerUserID, opts)
	}
}
