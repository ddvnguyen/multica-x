package daemon

// M-831: the owner-presence prompt part. These tests pin the three things the
// review called out — the degrade path never blocks a task and always leaves a
// note, the block is labelled with the presence timestamp it actually has, and
// a delta turn re-sends the block only when the state flipped or the turn is an
// ask/plan resume.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
	"github.com/multica-ai/multica/server/internal/moct"
)

func ownerStatusTask() Task {
	return Task{WorkspaceID: "ws-1", AgentID: "agent-1", IssueID: "issue-1"}
}

// Every degrade path must return an empty block (so no prompt option is added)
// and a part report that says why, so the run row can explain the missing part.
func TestOwnerStatusInjectPromptDegrades(t *testing.T) {
	t.Parallel()

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "moct-be is down", http.StatusInternalServerError)
	}))
	defer failing.Close()

	cases := []struct {
		name     string
		baseURL  string
		task     Task
		wantNote string
	}{
		{"seam off", "", ownerStatusTask(), "MOCT seam is off"},
		{"no workspace identity", "http://127.0.0.1:1", Task{}, "no workspace identity"},
		{"invalid base url", "not-a-url", ownerStatusTask(), "moct client construction failed"},
		{"presence fetch fails", failing.URL, ownerStatusTask(), "owner status fetch failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ownerStatusInjectPrompt(context.Background(), tc.baseURL, tc.task, nil)
			if got.Block != "" {
				t.Errorf("block = %q, want empty so no prompt option is added", got.Block)
			}
			if got.State != "" {
				t.Errorf("state = %q, want empty so no cursor entry is committed", got.State)
			}
			if got.Part.Part != initctx.PartOwnerStatus {
				t.Errorf("part = %q, want %q", got.Part.Part, initctx.PartOwnerStatus)
			}
			if !got.Part.Measured {
				t.Error("part is not measured; a degraded part must still say it was looked at")
			}
			if !strings.Contains(got.Part.Note, tc.wantNote) {
				t.Errorf("note = %q, want it to contain %q", got.Part.Note, tc.wantNote)
			}
		})
	}
}

func TestOwnerStatusInjectPromptRendersPresence(t *testing.T) {
	t.Parallel()

	var gotPath, gotWorkspace string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotWorkspace = r.URL.Query().Get("workspaceId")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"online","since":"2026-12-14T09:30:00Z","last_beat_at":"2026-12-14T09:31:00Z","surfaces":["web"]}`))
	}))
	defer server.Close()

	got := ownerStatusInjectPrompt(context.Background(), server.URL, ownerStatusTask(), nil)

	if gotPath != "/team/v1/presence" {
		t.Errorf("path = %q, want /team/v1/presence", gotPath)
	}
	if want := moct.WorkspaceRef("ws-1"); gotWorkspace != want {
		t.Errorf("workspaceId = %q, want %q", gotWorkspace, want)
	}
	if got.State != "online" {
		t.Errorf("state = %q, want online (the cursor value)", got.State)
	}
	if !strings.Contains(got.Block, "**online**") {
		t.Errorf("block = %q, want it to say the Owner is online", got.Block)
	}
	if !strings.Contains(got.Block, "Online since: 2026-12-14T09:30:00Z") {
		t.Errorf("block = %q, want the presence timestamp labelled \"Online since:\"", got.Block)
	}
	if strings.Contains(got.Block, "Last heartbeat") {
		t.Errorf("block = %q, still labels the presence timestamp as a heartbeat", got.Block)
	}
	if want := initctx.EstimateBytes(len(got.Block)); got.Part.Tokens != want {
		t.Errorf("part tokens = %d, want %d", got.Part.Tokens, want)
	}
	if !strings.Contains(got.Part.Note, "state=online") {
		t.Errorf("note = %q, want it to name the state", got.Part.Note)
	}
}

func TestRenderOwnerStatusBlock(t *testing.T) {
	t.Parallel()

	if got := renderOwnerStatusBlock(nil); got != "" {
		t.Errorf("nil presence rendered %q, want empty", got)
	}

	online := renderOwnerStatusBlock(&moct.Presence{State: "online"})
	if !strings.Contains(online, "`ask` tool") {
		t.Errorf("online block = %q, want it to permit the ask tool", online)
	}
	if strings.Contains(online, "Online since") {
		t.Errorf("online block = %q, want no timestamp line when presence carries none", online)
	}

	offline := renderOwnerStatusBlock(&moct.Presence{State: "offline", Since: "2026-12-14T09:30:00Z"})
	if !strings.Contains(offline, "**offline**") {
		t.Errorf("offline block = %q, want it to say the Owner is offline", offline)
	}
	if !strings.Contains(offline, "`ask` tool") {
		t.Errorf("offline block = %q, want it to keep the ask tool available", offline)
	}
	if strings.Contains(offline, "Do NOT") {
		t.Errorf("offline block = %q, want no \"Do NOT\" directive that discourages asking", offline)
	}
	if !strings.Contains(offline, "autonomously") {
		t.Errorf("offline block = %q, want it to encourage autonomous progress", offline)
	}
	if !strings.Contains(offline, "Architect") {
		t.Errorf("offline block = %q, want it to name the periodic Architect support wake", offline)
	}
	if strings.Contains(offline, "Online since") {
		t.Errorf("offline block = %q, want no online timestamp", offline)
	}
}

// A delta turn omits the block while the state is unchanged, and re-sends it
// when the state flipped or the turn resumes a parked ask/plan.
func TestOwnerStatusSendOnDeltaTurn(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		task  Task
		state string
		want  bool
	}{
		{
			name:  "unchanged online state is omitted",
			task:  Task{ContextCursor: map[string]string{ownerStatusCursorKey: "online"}},
			state: "online",
			want:  false,
		},
		{
			name:  "online to offline flip is sent",
			task:  Task{ContextCursor: map[string]string{ownerStatusCursorKey: "online"}},
			state: "offline",
			want:  true,
		},
		{
			name:  "offline to online flip is sent",
			task:  Task{ContextCursor: map[string]string{ownerStatusCursorKey: "offline"}},
			state: "online",
			want:  true,
		},
		{
			name:  "no committed state is sent",
			task:  Task{ContextCursor: map[string]string{"memory": "abc"}},
			state: "online",
			want:  true,
		},
		{
			name:  "unchanged state on an answered question is sent",
			task:  Task{TriggerEvidenceKind: "question_answer", ContextCursor: map[string]string{ownerStatusCursorKey: "online"}},
			state: "online",
			want:  true,
		},
		{
			name:  "unchanged state on a plan verdict is sent",
			task:  Task{TriggerEvidenceKind: "plan_verdict", ContextCursor: map[string]string{ownerStatusCursorKey: "offline"}},
			state: "offline",
			want:  true,
		},
		{
			name:  "degraded fetch has nothing to send",
			task:  Task{TriggerEvidenceKind: "question_answer"},
			state: "",
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ownerStatusSendOnDeltaTurn(tc.task, tc.state); got != tc.want {
				t.Errorf("ownerStatusSendOnDeltaTurn() = %v, want %v", got, tc.want)
			}
		})
	}
}

// The wiring the review asked for: an init turn always sends the block, a delta
// turn omits it while the state is unchanged, and a delta turn re-sends it on a
// flip or an ask/plan resume.
func TestPlanOwnerStatusPart(t *testing.T) {
	t.Parallel()

	block := renderOwnerStatusBlock(&moct.Presence{State: "online"})
	unchanged := map[string]string{ownerStatusCursorKey: "online"}

	cases := []struct {
		name      string
		task      Task
		block     string
		state     string
		deltaMode bool
		want      ownerStatusPartPlan
	}{
		{
			name:  "init turn sends the block",
			task:  Task{ContextCursor: unchanged},
			block: block,
			state: "online",
			want:  ownerStatusPartPlan{Mode: "init"},
		},
		{
			name:      "delta turn with unchanged state omits the block",
			task:      Task{ContextCursor: unchanged},
			block:     block,
			state:     "online",
			deltaMode: true,
			want:      ownerStatusPartPlan{Mode: "delta", Omit: true, Reused: true},
		},
		{
			name:      "delta turn with a flipped state sends the block",
			task:      Task{ContextCursor: unchanged},
			block:     block,
			state:     "offline",
			deltaMode: true,
			want:      ownerStatusPartPlan{Mode: "delta"},
		},
		{
			name:      "delta turn on an ask resume sends the block",
			task:      Task{TriggerEvidenceKind: "question_answer", ContextCursor: unchanged},
			block:     block,
			state:     "online",
			deltaMode: true,
			want:      ownerStatusPartPlan{Mode: "delta"},
		},
		{
			name:      "delta turn on a plan verdict sends the block",
			task:      Task{TriggerEvidenceKind: "plan_verdict", ContextCursor: unchanged},
			block:     block,
			state:     "online",
			deltaMode: true,
			want:      ownerStatusPartPlan{Mode: "delta"},
		},
		{
			name:      "degraded fetch has no block to send",
			task:      Task{ContextCursor: unchanged},
			block:     "",
			state:     "",
			deltaMode: true,
			want:      ownerStatusPartPlan{Mode: "delta"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := planOwnerStatusPart(tc.task, tc.block, tc.state, tc.deltaMode); got != tc.want {
				t.Errorf("planOwnerStatusPart() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The owner-status cursor key must not be read as a turn-prompt part: it is
// tracked separately, exactly like "memory", or every delta turn would fall
// back to init.
func TestComposerDeltaModeSkipsOwnerStatusKey(t *testing.T) {
	t.Parallel()

	cursor := map[string]string{}
	cursor["memory"] = initctx.Hash("## memory\n")
	cursor[ownerStatusCursorKey] = "online"
	task := Task{
		ID:                   "task-1",
		ContextComposerDelta: true,
		PriorSessionID:       "sess-1",
		ContextCursor:        cursor,
	}
	if !composerDeltaMode(task) {
		t.Error("composerDeltaMode = false; the owner_status cursor key must be skipped like memory")
	}
}
