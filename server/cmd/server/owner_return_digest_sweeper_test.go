package main

// M-833: the presence-aware ask ladder and the Owner return digest.
//
// The sweeper reads moct-be through the client built from MOCT_BASE_URL, so
// these tests spin an httptest backend for that one read and drive
// sweepAskPlanParks / sweepOwnerReturnDigest directly, exactly like
// TestMoctPendingSweeperNotifiesManagersOnce does for the memory pending sweep.
//
// They pin the ladder the plan names:
//
//  1. auto_approve cards wait on their own timeout when the Owner is online
//     (900s, or the project override) and on the 300–600s floor when offline;
//  2. an explicit card-level timeout wins over both;
//  3. a moct-be outage, a 5xx and a timeout are all treated as online —
//     fail-conservative, never fast-auto-approve;
//  4. an unknown/empty presence state is not read as offline;
//  5. a 'wait' card is never auto-approved;
//  6. the return digest fires once per offline -> online transition when there
//     is something to show, is silent on a later online round and on an
//     offline -> offline read, and stays silent while moct-be is down.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/moct"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// setMoctBaseURL points the sweeper at a fake moct-be for one test. The
// process-wide env is what the sweeper reads, so the swap is scoped and
// restored in Cleanup. Tests that mutate it must not call t.Parallel.
func setMoctBaseURL(t *testing.T, raw string) {
	t.Helper()
	old, had := os.LookupEnv("MOCT_BASE_URL")
	if err := os.Setenv("MOCT_BASE_URL", raw); err != nil {
		t.Fatalf("set MOCT_BASE_URL: %v", err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("MOCT_BASE_URL", old)
			return
		}
		_ = os.Unsetenv("MOCT_BASE_URL")
	})
}

// fakeMoctPresence answers GET /team/v1/presence with the given state and
// counts requests, so a test can tell a sweep's round from a stale read.
type fakeMoctPresence struct {
	url     string
	state   string
	status  int
	delay   time.Duration
	err     error
	request atomic.Int64
}

func newFakeMoctPresence(t *testing.T, state string) *fakeMoctPresence {
	t.Helper()
	return newFakeMoctPresenceStatus(t, state, http.StatusOK, 0, nil)
}

func newFakeMoctPresenceStatus(t *testing.T, state string, status int, delay time.Duration, err error) *fakeMoctPresence {
	t.Helper()
	f := &fakeMoctPresence{state: state, status: status, delay: delay, err: err}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/team/v1/presence" || r.Method != http.MethodGet {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		f.request.Add(1)
		if f.delay > 0 {
			time.Sleep(f.delay)
		}
		if f.err != nil {
			http.Error(w, "moct-be unavailable", http.StatusBadGateway)
			return
		}
		if f.status != http.StatusOK {
			w.WriteHeader(f.status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"state":%q,"since":"","last_beat_at":"","surfaces":[]}`, f.state)
	}))
	t.Cleanup(backend.Close)
	f.url = backend.URL
	return f
}

// autoApproveParkFixture is the ask-plan fixture the ladder tests share: an
// auto_approve card with no card-level timeout, parked past the 300s offline
// floor. The workspace sets the offline floor explicitly so the test states
// the number it relies on instead of inheriting a default.
func autoApproveParkFixture(t *testing.T, age time.Duration) askPlanSweepFixture {
	t.Helper()
	return setupAskPlanSweepFixture(t, askPlanSweepOpts{
		parkAge:           age,
		autoApprove:       true,
		noCardTimeout:     true,
		leadType:          "agent",
		workspaceSettings: `{"ask_plan_offline_timeout_seconds":300}`,
	})
}

// cardState reads a card's status and provenance in one query.
func cardState(t *testing.T, cardID string) (status, byType string) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(),
		`SELECT status, answered_by_type FROM agent_question_card WHERE id = $1`, cardID).
		Scan(&status, &byType); err != nil {
		t.Fatalf("read card %s: %v", cardID, err)
	}
	return status, byType
}

// TestAskPlanTimeout_PresenceOnlineExtendsTheDeadline pins the online branch:
// a 320s park is past the offline floor but well inside the 900s online
// deadline, so with the Owner online it must not be auto-approved yet.
func TestAskPlanTimeout_PresenceOnlineExtendsTheDeadline(t *testing.T) {
	fx := autoApproveParkFixture(t, 320*time.Second)
	presence := newFakeMoctPresence(t, "online")
	setMoctBaseURL(t, presence.url)

	if handled := sweepAskPlanRound(t); handled != 0 {
		t.Fatalf("handled = %d with the Owner online, want 0 (900s online deadline)", handled)
	}
	if got := presence.request.Load(); got != 1 {
		t.Fatalf("moct-be reads = %d, want 1 (one sweep round)", got)
	}
	if status, byType := cardState(t, fx.cardID); status != "open" || byType != "member" {
		t.Fatalf("card = %q/%q, want open/member (not auto-approved)", status, byType)
	}
	if resumeID, _ := askPlanResumeTask(t, fx.issueID, fx.taskID); resumeID != "" {
		t.Fatal("a park inside the online deadline must not resume")
	}
}

// TestAskPlanTimeout_PresenceOfflineApprovesAtTheFloor pins the offline branch:
// a 320s park past the 300s floor fires the declared defaults, recorded as
// auto_default with no person.
func TestAskPlanTimeout_PresenceOfflineApprovesAtTheFloor(t *testing.T) {
	fx := autoApproveParkFixture(t, 320*time.Second)
	setMoctBaseURL(t, newFakeMoctPresence(t, "offline").url)

	if handled := sweepAskPlanRound(t); handled != 1 {
		t.Fatalf("handled = %d with the Owner offline, want 1", handled)
	}
	if status, byType := cardState(t, fx.cardID); status != "answered" || byType != service.AnsweredByAutoDefault {
		t.Fatalf("card = %q/%q, want answered/auto_default", status, byType)
	}
	if resumeID, _ := askPlanResumeTask(t, fx.issueID, fx.taskID); resumeID == "" {
		t.Fatal("the offline auto-approval must resume the parked run")
	}
}

// TestAskPlanTimeout_PresenceOnlineDoesNotExtendAnExpiredPark pins the other
// half of the dynamic rule: at 1000s the online deadline has also passed, so
// the round fires — the presence read did not freeze the deadline at an old
// offline value, and a fresh online read did not save a park that is past it.
func TestAskPlanTimeout_PresenceOnlineDoesNotExtendAnExpiredPark(t *testing.T) {
	fx := autoApproveParkFixture(t, 1000*time.Second)
	setMoctBaseURL(t, newFakeMoctPresence(t, "online").url)

	if handled := sweepAskPlanRound(t); handled != 1 {
		t.Fatalf("handled = %d with the Owner online past 900s, want 1", handled)
	}
	if status, byType := cardState(t, fx.cardID); status != "answered" || byType != service.AnsweredByAutoDefault {
		t.Fatalf("card = %q/%q, want answered/auto_default", status, byType)
	}
}

// TestAskPlanTimeout_ExplicitCardTimeoutWinsOverPresence pins the
// "without an explicit tighter/override rule" clause: a card-level
// timeout_seconds is authoritative and the presence read is skipped entirely.
func TestAskPlanTimeout_ExplicitCardTimeoutWinsOverPresence(t *testing.T) {
	fx := autoApproveParkFixture(t, 200*time.Second)
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_question_card SET timeout_seconds = 60 WHERE id = $1`, fx.cardID); err != nil {
		t.Fatalf("set card timeout: %v", err)
	}
	presence := newFakeMoctPresence(t, "online")
	setMoctBaseURL(t, presence.url)

	if handled := sweepAskPlanRound(t); handled != 1 {
		t.Fatalf("handled = %d with a 60s card deadline, want 1", handled)
	}
	if got := presence.request.Load(); got != 0 {
		t.Fatalf("moct-be reads = %d, want 0: an explicit card timeout must skip the presence read", got)
	}
}

// TestAskPlanTimeout_MoctBe5xxIsConservative pins fail-conservative on an
// error response: the 320s park must not auto-approve just because the
// offline floor would have.
func TestAskPlanTimeout_MoctBe5xxIsConservative(t *testing.T) {
	fx := autoApproveParkFixture(t, 320*time.Second)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer backend.Close()
	setMoctBaseURL(t, backend.URL)

	if handled := sweepAskPlanRound(t); handled != 0 {
		t.Fatalf("handled = %d with moct-be 5xx, want 0 (fail-conservative, not fast-auto-approve)", handled)
	}
	if status, byType := cardState(t, fx.cardID); status != "open" || byType != "member" {
		t.Fatalf("card = %q/%q, want open/member after a moct-be 5xx", status, byType)
	}
}

// TestAskPlanTimeout_MoctBeSlowIsConservative pins the read timeout: a response
// that takes longer than the sweeper's 2s budget is an outage, not a signal.
func TestAskPlanTimeout_MoctBeSlowIsConservative(t *testing.T) {
	fx := autoApproveParkFixture(t, 320*time.Second)
	setMoctBaseURL(t, newFakeMoctPresenceStatus(t, "offline", http.StatusOK, 3*time.Second, nil).url)

	if handled := sweepAskPlanRound(t); handled != 0 {
		t.Fatalf("handled = %d with a slow moct-be, want 0 (fail-conservative)", handled)
	}
	if status, _ := cardState(t, fx.cardID); status != "open" {
		t.Fatalf("card status = %q, want open after a slow moct-be", status)
	}
}

// TestAskPlanTimeout_MoctBeUnconfiguredIsConservative pins the missing-backend
// path: no MOCT_BASE_URL must not turn into fast-auto-approve.
func TestAskPlanTimeout_MoctBeUnconfiguredIsConservative(t *testing.T) {
	fx := autoApproveParkFixture(t, 320*time.Second)
	old, had := os.LookupEnv("MOCT_BASE_URL")
	_ = os.Unsetenv("MOCT_BASE_URL")
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("MOCT_BASE_URL", old)
		}
	})

	if handled := sweepAskPlanRound(t); handled != 0 {
		t.Fatalf("handled = %d with MOCT_BASE_URL unset, want 0", handled)
	}
	if status, _ := cardState(t, fx.cardID); status != "open" {
		t.Fatalf("card status = %q, want open with no MOCT backend", status)
	}
}

// TestAskPlanTimeout_WaitCardNeverAutoApproved pins that the ladder only
// touches auto_approve cards: a wait card older than every deadline stays
// open and is settled (not answered) by the round.
func TestAskPlanTimeout_WaitCardNeverAutoApproved(t *testing.T) {
	fx := setupAskPlanSweepFixture(t, askPlanSweepOpts{
		parkAge:  320 * time.Second,
		leadType: "agent",
	})
	setMoctBaseURL(t, newFakeMoctPresence(t, "offline").url)

	if handled := sweepAskPlanRound(t); handled != 1 {
		t.Fatalf("handled = %d, want 1 (the wait settles silently, not answered)", handled)
	}
	if status, byType := cardState(t, fx.cardID); status != "open" || byType != "member" {
		t.Fatalf("wait card = %q/%q, want open/member", status, byType)
	}
}

// TestAskPlanTimeout_UnknownPresenceIsConservative pins the unknown/empty
// presence rule: an unrecognized state must not be read as offline (fast) and
// must not freeze a stale online value.
func TestAskPlanTimeout_UnknownPresenceIsConservative(t *testing.T) {
	fx := autoApproveParkFixture(t, 320*time.Second)
	setMoctBaseURL(t, newFakeMoctPresenceStatus(t, "unknown", http.StatusOK, 0, nil).url)

	if handled := sweepAskPlanRound(t); handled != 0 {
		t.Fatalf("handled = %d with an unknown presence state, want 0", handled)
	}
	if status, _ := cardState(t, fx.cardID); status != "open" {
		t.Fatalf("card status = %q, want open for an unknown presence state", status)
	}
}

// TestAskPlanTimeout_PresenceReadFailureDoesNotEscalateTheWrongWay pins that a
// missing backend also skips the ~50% reminder branch for an auto_approve
// card that is inside the offline window: no reminder, no answer.
func TestAskPlanTimeout_MoctBeDownInsideWindowSkipsReminder(t *testing.T) {
	fx := autoApproveParkFixture(t, 100*time.Second)
	old, had := os.LookupEnv("MOCT_BASE_URL")
	_ = os.Unsetenv("MOCT_BASE_URL")
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("MOCT_BASE_URL", old)
		}
	})
	if handled := sweepAskPlanRound(t); handled != 0 {
		t.Fatalf("handled = %d inside the window with moct-be down, want 0", handled)
	}
	var reminded pgtype.Timestamptz
	if err := testPool.QueryRow(context.Background(),
		`SELECT reminded_at FROM agent_question_card WHERE id = $1`, fx.cardID).Scan(&reminded); err != nil {
		t.Fatalf("read card: %v", err)
	}
	if reminded.Valid {
		t.Fatal("a card parked 100s ago must not be reminded while moct-be is down")
	}
	_ = dbid.NewV7
}

// ---- Owner return digest ----

// uuidParam parses a workspace id for a sweeper call.
func uuidParam(id string) pgtype.UUID {
	return util.MustParseUUID(id)
}

// testPoolRuntimeID returns the first agent runtime in the test database, the
// slot handlerTestRuntimeID uses for handler tests. These fixtures live in this
// package, so they need their own lookup.
func testPoolRuntimeID(t *testing.T) string {
	t.Helper()
	var runtimeID string
	if err := testPool.QueryRow(context.Background(),
		`SELECT id FROM agent_runtime ORDER BY created_at ASC LIMIT 1`).Scan(&runtimeID); err != nil {
		t.Fatalf("read agent runtime: %v", err)
	}
	return runtimeID
}

// digestFixture owns one workspace with a single owner (the fixture user), one
// pending wait card, one open plan, and one recent auto_default card. Every
// row is cleaned up with the test.
type digestFixture struct {
	workspaceID string
	waitCardID  string
	planID      string
	autoCardID  string
}

func newDigestFixture(t *testing.T, waitCards, plans, autoCards int) digestFixture {
	t.Helper()
	ctx := context.Background()
	// The fixture owns one private workspace, not the shared test workspace.
	// fx is a Fixture bound to that workspace once its id exists.
	fx := dbfx.New(testPool, "", testUserID)

	wsID := fx.Insert(t, "workspace", testutil.Cols{
		"name":     "M-833 digest",
		"slug":     "m833-digest-" + fmt.Sprintf("%d", time.Now().UnixNano()),
		"settings": `{}`,
	})
	fx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID)

	projectID := dbfx.New(testPool, wsID, testUserID).Project(t, "M-833 digest project")
	issueID := fx.Insert(t, "issue", testutil.Cols{
		"workspace_id": wsID,
		"title":        "M-833 digest issue",
		"status":       "todo",
		"priority":     "none",
		"creator_type": "member",
		"creator_id":   testUserID,
		"project_id":   projectID,
		"position":     0,
		"number":       1,
		"triage_state": nil,
	})
	agentID := dbfx.New(testPool, wsID, testUserID).Agent(t, "M-833 digest agent", testPoolRuntimeID(t))
	runnerID := fx.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "status": "blocked",
		"runtime_id": util.MustParseUUID(testPoolRuntimeID(t)),
	})

	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM inbox_item WHERE workspace_id = $1 AND type = 'owner_return_digest'`, wsID)
		testPool.Exec(ctx, `DELETE FROM agent_question_card WHERE workspace_id = $1`, wsID)
		testPool.Exec(ctx, `DELETE FROM agent_plan WHERE workspace_id = $1`, wsID)
		testPool.Exec(ctx, `DELETE FROM workspace WHERE id = $1`, wsID)
	})

	digest := digestFixture{workspaceID: wsID}
	fmt.Println("DIGFIXTURE ws", wsID)
	fmt.Println("DIGFIXTURE ws", wsID, "wait", digest.waitCardID, "plan", digest.planID, "auto", digest.autoCardID)

	insertWaitCard := func(id string) {
		if _, err := testPool.Exec(ctx, `
			INSERT INTO agent_question_card (id, workspace_id, issue_id, task_id, agent_id,
				status, questions, timeout_action, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, 'open', '[]'::jsonb, 'wait', now(), now())`,
			id, wsID, issueID, runnerID, agentID); err != nil {
			t.Fatalf("insert wait card: %v", err)
		}
	}
	insertPlan := func(id string) {
		if _, err := testPool.Exec(ctx, `
			INSERT INTO agent_plan (id, workspace_id, issue_id, task_id, agent_id, title,
				status, revision, submitted_revision, sections, updated_at)
			VALUES ($1, $2, $3, $4, $5, 'M-833 open plan', 'in_review', 1, 1, '[]'::jsonb, now())`,
			id, wsID, issueID, runnerID, agentID); err != nil {
			t.Fatalf("insert plan: %v", err)
		}
	}
	insertAutoDefault := func(id string, agoSeconds int) {
		if _, err := testPool.Exec(ctx, `
			INSERT INTO agent_question_card (id, workspace_id, issue_id, task_id, agent_id,
				status, questions, answers, answered_by, answered_at, created_at, updated_at,
				timeout_action, answered_by_type)
			VALUES ($1, $2, $3, $4, $5, 'answered', '[]'::jsonb, '[{"selected":[0]}]'::jsonb,
			        NULL, now() - make_interval(secs => $6), now(), now(),
			        'auto_approve', 'auto_default')`,
			id, wsID, issueID, runnerID, agentID, agoSeconds); err != nil {
			t.Fatalf("insert auto-default card: %v", err)
		}
	}

	for i := 0; i < waitCards; i++ {
		digest.waitCardID = util.UUIDToString(dbid.NewV7())
		insertWaitCard(digest.waitCardID)
	}
	for i := 0; i < plans; i++ {
		digest.planID = util.UUIDToString(dbid.NewV7())
		insertPlan(digest.planID)
	}
	digest.autoCardID = util.UUIDToString(dbid.NewV7())
	insertAutoDefault(digest.autoCardID, 120)
	fmt.Println("DIGFIXTURE auto", digest.autoCardID)
	for i := 1; i < autoCards; i++ {
		id := util.UUIDToString(dbid.NewV7())
		insertAutoDefault(id, 100+i)
	}
	return digest
}

// digestCountInbox counts unread owner_return_digest rows for the workspace.
func digestCountInbox(t *testing.T, workspaceID string) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM inbox_item WHERE workspace_id = $1 AND type = 'owner_return_digest'`,
		workspaceID).Scan(&n); err != nil {
		t.Fatalf("count digest items: %v", err)
	}
	return n
}

// digestPresenceState reads the sweeper's stored state for a workspace.
func digestPresenceState(t *testing.T, workspaceID string) (state string, since, digestAt pgtype.Timestamptz) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(),
		`SELECT last_state, last_state_since, COALESCE(last_digest_at, 'epoch'::timestamptz)
		 FROM owner_presence_state WHERE workspace_id = $1`, workspaceID).
		Scan(&state, &since, &digestAt); err != nil {
		t.Fatalf("read presence state: %v", err)
	}
	return state, since, digestAt
}

// TestOwnerReturnDigestFiresOnceOnReturn pins the core invariant: one offline
// -> online transition with something to show produces exactly one inbox item,
// and the next online round produces none.
func TestOwnerReturnDigestFiresOnceOnReturn(t *testing.T) {
	if testPool == nil {
		t.Skip("no test database")
	}
	fx := newDigestFixture(t, 1, 1, 1)
	queries := db.New(testPool)
	bus := events.New()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"state":"online","since":"","last_beat_at":"","surfaces":[]}`)
	}))
	defer backend.Close()
	setMoctBaseURL(t, backend.URL)
	client, err := moct.NewClient(moct.Config{BaseURL: backend.URL})
	if err != nil {
		t.Fatal(err)
	}

	if n, err := sweepOwnerReturnDigestWorkspace(context.Background(), queries, bus, client, uuidParam(fx.workspaceID)); err != nil || n != 1 {
		t.Fatalf("first round emitted = %d, err = %v, want 1 (offline -> online)", n, err)
	}
	if got := digestCountInbox(t, fx.workspaceID); got != 1 {
		t.Fatalf("digest items = %d, want 1", got)
	}
	if state, _, digestAt := digestPresenceState(t, fx.workspaceID); state != "online" || !digestAt.Valid {
		t.Fatalf("stored state = %q digest_at valid=%v, want online with a digest", state, digestAt.Valid)
	}

	// A later online round must not emit a second fx.
	if n, err := sweepOwnerReturnDigestWorkspace(context.Background(), queries, bus, client, uuidParam(fx.workspaceID)); err != nil || n != 0 {
		t.Fatalf("second round emitted = %d, err = %v, want 0", n, err)
	}
	if got := digestCountInbox(t, fx.workspaceID); got != 1 {
		t.Fatalf("digest items after a second online round = %d, want 1", got)
	}
}

// TestOwnerReturnDigestSilentWhileOffline pins the other transition: a
// repeated offline read after the digest does not emit again, and an offline
// workspace with no prior online state does not invent one.
func TestOwnerReturnDigestSilentWhileOffline(t *testing.T) {
	if testPool == nil {
		t.Skip("no test database")
	}
	fx := newDigestFixture(t, 1, 1, 1)
	queries := db.New(testPool)
	bus := events.New()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"state":"offline","since":"","last_beat_at":"","surfaces":[]}`)
	}))
	defer backend.Close()
	setMoctBaseURL(t, backend.URL)
	client, err := moct.NewClient(moct.Config{BaseURL: backend.URL})
	if err != nil {
		t.Fatal(err)
	}

	// Seed an offline state first (as the workspace had it before this run), so
	// the first offline read is a repeat on the same state and the next one
	// stays silent; a first-ever offline read must not fabricate a return.
	if err := queries.UpsertOwnerPresenceState(context.Background(), db.UpsertOwnerPresenceStateParams{
		WorkspaceID:    util.MustParseUUID(fx.workspaceID),
		LastState:      "offline",
		LastStateSince: pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true},
	}); err != nil {
		t.Fatalf("seed offline state: %v", err)
	}
	// First seen offline: no transition, no fx.
	if n, err := sweepOwnerReturnDigestWorkspace(context.Background(), queries, bus, client, uuidParam(fx.workspaceID)); err != nil || n != 0 {
		t.Fatalf("first offline round emitted = %d, err = %v, want 0", n, err)
	}
	if got := digestCountInbox(t, fx.workspaceID); got != 0 {
		t.Fatalf("digest items after an offline first round = %d, want 0", got)
	}
	// Still offline: still none.
	if n, err := sweepOwnerReturnDigestWorkspace(context.Background(), queries, bus, client, uuidParam(fx.workspaceID)); err != nil || n != 0 {
		t.Fatalf("second offline round emitted = %d, err = %v, want 0", n, err)
	}
	if got := digestCountInbox(t, fx.workspaceID); got != 0 {
		t.Fatalf("digest items after repeated offline rounds = %d, want 0", got)
	}
}

// TestOwnerReturnDigestSilentWhenNothingToShow pins the "skip if both lists are
// empty" rule: an online transition with no wait card, plan or auto_default
// card must not create an item.
func TestOwnerReturnDigestSilentWhenNothingToShow(t *testing.T) {
	if testPool == nil {
		t.Skip("no test database")
	}
	// An owner-only workspace: no wait card, plan or auto_default card, so a
	// return has nothing to report.
	fx := dbfx.New(testPool, "", testUserID)
	wsID := fx.Insert(t, "workspace", testutil.Cols{
		"name":     "M-833 digest empty",
		"slug":     "m833-digest-empty-" + fmt.Sprintf("%d", time.Now().UnixNano()),
		"settings": `{}`,
	})
	fx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, wsID)
	})
	queries := db.New(testPool)
	bus := events.New()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"state":"online","since":"","last_beat_at":"","surfaces":[]}`)
	}))
	defer backend.Close()
	setMoctBaseURL(t, backend.URL)
	client, err := moct.NewClient(moct.Config{BaseURL: backend.URL})
	if err != nil {
		t.Fatal(err)
	}
	// Seed an offline state so the next read is the transition, with no rows.
	if err := queries.UpsertOwnerPresenceState(context.Background(), db.UpsertOwnerPresenceStateParams{
		WorkspaceID:    util.MustParseUUID(wsID),
		LastState:      "offline",
		LastStateSince: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("seed offline state: %v", err)
	}
	if n, err := sweepOwnerReturnDigestWorkspace(context.Background(), queries, bus, client, util.MustParseUUID(wsID)); err != nil || n != 0 {
		t.Fatalf("emitted = %d, err = %v, want 0 with nothing pending", n, err)
	}
	if got := digestCountInbox(t, wsID); got != 0 {
		t.Fatalf("digest items = %d, want 0 when nothing is pending", got)
	}
}

// TestOwnerReturnDigestOutageDoesNotFabricateTransition pins the digest
// sweeper's unknown-state fix: an unrecognized/empty presence value leaves the
// stored state untouched, so an offline -> online transition cannot be lost
// (or invented) by an outage.
func TestOwnerReturnDigestOutageDoesNotFabricateTransition(t *testing.T) {
	if testPool == nil {
		t.Skip("no test database")
	}
	fx := newDigestFixture(t, 1, 0, 0)
	queries := db.New(testPool)
	bus := events.New()

	// Seed an offline state.
	if err := queries.UpsertOwnerPresenceState(context.Background(), db.UpsertOwnerPresenceStateParams{
		WorkspaceID:    util.MustParseUUID(fx.workspaceID),
		LastState:      "offline",
		LastStateSince: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("seed offline state: %v", err)
	}

	// Backend answers "unknown": must not overwrite last_state.
	unknown := newFakeMoctPresenceStatus(t, "unknown", http.StatusOK, 0, nil)
	setMoctBaseURL(t, unknown.url)
	client, err := moct.NewClient(moct.Config{BaseURL: unknown.url})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := sweepOwnerReturnDigestWorkspace(context.Background(), queries, bus, client, uuidParam(fx.workspaceID)); err != nil || n != 0 {
		t.Fatalf("emitted = %d, err = %v, want 0 while presence is unknown", n, err)
	}
	if state, _, _ := digestPresenceState(t, fx.workspaceID); state != "offline" {
		t.Fatalf("stored state = %q, want offline untouched after an unknown read", state)
	}

	// A hard outage must be equally inert.
	outage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer outage.Close()
	setMoctBaseURL(t, outage.URL)
	client2, err := moct.NewClient(moct.Config{BaseURL: outage.URL})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := sweepOwnerReturnDigestWorkspace(context.Background(), queries, bus, client2, uuidParam(fx.workspaceID)); err != nil || n != 0 {
		t.Fatalf("emitted = %d, err = %v, want 0 during an outage", n, err)
	}
	if state, _, _ := digestPresenceState(t, fx.workspaceID); state != "offline" {
		t.Fatalf("stored state = %q, want offline untouched during an outage", state)
	}

	// The genuine transition afterwards must still fire exactly once.
	online := newFakeMoctPresence(t, "online")
	setMoctBaseURL(t, online.url)
	client3, err := moct.NewClient(moct.Config{BaseURL: online.url})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := sweepOwnerReturnDigestWorkspace(context.Background(), queries, bus, client3, uuidParam(fx.workspaceID)); err != nil || n != 1 {
		t.Fatalf("emitted = %d, err = %v, want 1 when the Owner really returns", n, err)
	}
	if got := digestCountInbox(t, fx.workspaceID); got != 1 {
		t.Fatalf("digest items = %d, want 1 after the real transition", got)
	}
}

func TestOwnerReturnDigestIsOptIn(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "true": true} {
		t.Setenv("MULTICA_OWNER_RETURN_DIGEST_ENABLED", value)
		if got := ownerReturnDigestEnabled(); got != want {
			t.Errorf("value %q: enabled = %v, want %v", value, got, want)
		}
	}
}
