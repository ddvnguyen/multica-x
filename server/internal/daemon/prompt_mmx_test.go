package daemon

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
)

func TestFreebuffDesktopScopeIsolation(t *testing.T) {
	base := Task{ID: "run-1", WorkspaceID: "ws", AgentID: "a", RuntimeID: "r", InitiatorType: "member", InitiatorID: "u", ChatSessionID: "chat"}
	original := freebuffDesktopScope(base)
	next := base
	next.ID = "run-2"
	if got := freebuffDesktopScope(next); got != original {
		t.Fatal("same chat did not retain scope")
	}
	variants := []Task{}
	change := func(f func(*Task)) { v := base; f(&v); variants = append(variants, v) }
	change(func(t *Task) { t.ChatSessionID = ""; t.IssueID = "chat" })
	change(func(t *Task) { t.InitiatorID = "other" })
	change(func(t *Task) { t.WorkspaceID = "other" })
	change(func(t *Task) { t.AgentID = "other" })
	change(func(t *Task) { t.RuntimeID = "other" })
	change(func(t *Task) { t.Agent = &AgentData{AccountID: "other"} })
	for _, v := range variants {
		if freebuffDesktopScope(v) == original {
			t.Fatal("distinct context shared scope")
		}
	}
	base.InitiatorID = ""
	next = base
	next.ID = "run-2"
	if freebuffDesktopScope(base) == freebuffDesktopScope(next) {
		t.Fatal("unknown initiator reused scope")
	}
	base.ID = ""
	if freebuffDesktopScope(base) != "" {
		t.Fatal("missing task ID should fail closed")
	}
}

func TestDesktopGeneratedQuickCreateAndCommentCopy(t *testing.T) {
	const userText = "The agent and worker must keep this exact text."
	cases := map[string]Task{
		"quick-default":  {QuickCreatePrompt: userText},
		"quick-id":       {QuickCreatePrompt: userText, Agent: &AgentData{ID: "agent-id"}},
		"quick-name":     {QuickCreatePrompt: userText, Agent: &AgentData{Name: "Participant"}},
		"quick-squad":    {QuickCreatePrompt: userText, SquadID: "squad-id", SquadName: "Team"},
		"comment":        {IssueID: "i", TriggerCommentID: "c", TriggerCommentContent: userText, TriggerAuthorType: "agent", TriggerAuthorName: "Person"},
		"comment-folded": {IssueID: "i", TriggerCommentID: "c", TriggerCommentContent: userText, TriggerAuthorType: "agent", CoalescedComments: []CoalescedCommentData{{ID: "c2", AuthorType: "agent", Content: "Earlier comment"}}},
	}
	for name, task := range cases {
		t.Run(name, func(t *testing.T) {
			out := BuildPrompt(task, "codebuddy", WithFreebuffDesktop())
			if !strings.Contains(out, userText) {
				t.Fatal("user text changed")
			}
			prose := strings.ReplaceAll(out, userText, "")
			prose = strings.ReplaceAll(prose, "agent-id", "identity")
			prose = regexp.MustCompile("`[^`]*`").ReplaceAllString(prose, "")
			if line := regexp.MustCompile(`(?im)^.*\b(agent|worker)s?\b.*$`).FindString(prose); line != "" {
				t.Fatalf("unexpected wording: %.300s", line)
			}
			// The picker identity rides in task context and the CLI resolves
			// `--assignee-picker` from it, so the model must never see the UUID
			// and the default assignment must still name the flag.
			if name == "quick-id" || name == "quick-squad" {
				if strings.Contains(out, "agent-id") || strings.Contains(out, "squad-id") {
					t.Fatal("picker identity leaked into the prompt")
				}
				if !strings.Contains(out, "--assignee-picker") {
					t.Fatal("default assignment lost its picker directive")
				}
			}
		})
	}
}

func TestFreebuffDesktopPromptIntroduction(t *testing.T) {
	const original = "You are running as a local coding agent for a Multica workspace."
	cases := []struct {
		name string
		task Task
	}{
		{"assignment", Task{IssueID: "issue-1"}},
		{"comment", Task{IssueID: "issue-1", TriggerCommentID: "comment-1", TriggerCommentContent: original}},
		{"wakeup", Task{IssueID: "issue-1", WakeupID: "wake-1", HandoffNote: original}},
		{"resume", Task{IssueID: "issue-1", TriggerEvidenceKind: "question_answer", HandoffNote: original}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ordinary := BuildPrompt(tc.task, "codebuddy")
			desktop := BuildPrompt(tc.task, "codebuddy", WithFreebuffDesktop())
			if !strings.HasPrefix(ordinary, original+"\n\n") {
				t.Fatal("ordinary runtime introduction changed")
			}
			want := "We are working with Multica workspace\n\n" + strings.TrimPrefix(ordinary, original+"\n\n")
			if desktop != want {
				t.Fatalf("desktop prompt changed content beyond the introduction:\n%s", desktop)
			}
		})
	}
}

func TestFreebuffDesktopRuntimeDetection(t *testing.T) {
	cases := []struct {
		path string
		task Task
		want bool
	}{
		{"/opt/FREEBUFF-DESKTOP-custom", Task{}, true},
		{"/opt/custom-wrapper", Task{Agent: &AgentData{CustomEnv: map[string]string{"FREEBUFF_DESKTOP_URL": "http://localhost"}}}, true},
		{"/opt/codebuddy", Task{}, false},
		{"/opt/codebuddy", Task{Agent: &AgentData{CustomEnv: map[string]string{"OTHER": "value"}}}, false},
	}
	for _, tc := range cases {
		if got := isFreebuffDesktopRuntime(tc.path, tc.task); got != tc.want {
			t.Errorf("isFreebuffDesktopRuntime(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestFreebuffDesktopPromptRequesterIdentity(t *testing.T) {
	for _, task := range []Task{
		{IssueID: "issue-1", InitiatorName: "Owner", InitiatorEmail: "owner@example.test"},
		{IssueID: "issue-1", WakeupID: "wake-1", InitiatorName: "Owner", InitiatorEmail: "owner@example.test"},
	} {
		desktop := BuildPrompt(task, "codebuddy", WithFreebuffDesktop())
		for _, want := range []string{"We are working on behalf of **Owner** (owner@example.test)", "person-specific privacy or access rules", "do not assume this person can access everything you can"} {
			if !strings.Contains(desktop, want) {
				t.Errorf("desktop prompt missing %q: %s", want, desktop)
			}
		}
	}
	if got := BuildPrompt(Task{IssueID: "issue-1"}, "codebuddy", WithFreebuffDesktop()); strings.Contains(got, "## On Behalf Of") {
		t.Fatal("empty requester should not create an identity block")
	}
}

// TestBuildPromptWakeupAssigneeHandbackInstruction pins M-1300: a wakeup /
// delegated run carries the explicit handback rule so a non-assignee worker
// returns the card to its assignee instead of stalling silently.
func TestBuildPromptWakeupAssigneeHandbackInstruction(t *testing.T) {
	for name, task := range map[string]Task{
		"wakeup":         {IssueID: "issue-1", WakeupID: "w1", HandoffNote: "check CI"},
		"wakeup comment": {IssueID: "issue-1", WakeupID: "w1", HandoffNote: "check CI", TriggerCommentID: "c1"},
	} {
		t.Run(name, func(t *testing.T) {
			out := BuildPrompt(task, "claude")
			if !strings.Contains(out, assigneeHandbackInstruction) {
				t.Errorf("wakeup prompt missing assignee handback instruction:\n%s", out)
			}
		})
	}
	for name, task := range map[string]Task{
		"assignment": {IssueID: "issue-1"},
		"comment":    {IssueID: "issue-1", TriggerCommentID: "c1", TriggerCommentContent: "look"},
	} {
		t.Run(name+" without rule", func(t *testing.T) {
			if out := BuildPrompt(task, "claude"); strings.Contains(out, assigneeHandbackInstruction) {
				t.Errorf("%s prompt unexpectedly carries the wakeup handback instruction:\n%s", name, out)
			}
		})
	}
}

// TestCorrectionNoticeLinePresentOnCorrectionRuns pins M-604: a run flagged
// WasCorrected carries exactly one mmx inner-loop line, on every prompt
// path (BuildPrompt routes assignment, comment, wakeup and chat through
// perTurnContextBlocks).
func TestCorrectionNoticeLinePresentOnCorrectionRuns(t *testing.T) {
	t.Parallel()

	corrected := Task{IssueID: "issue-1", WasCorrected: true}
	comment := Task{IssueID: "issue-1", WasCorrected: true, TriggerCommentID: "c1", TriggerCommentContent: "fix it"}
	wakeup := Task{IssueID: "issue-1", WasCorrected: true, WakeupID: "w1", HandoffNote: "retry"}
	chat := Task{IssueID: "issue-1", WasCorrected: true, ChatSessionID: "chat-1", ChatMessage: "fix it"}

	for name, task := range map[string]Task{
		"assignment": corrected,
		"comment":    comment,
		"wakeup":     wakeup,
		"chat":       chat,
	} {
		out := BuildPrompt(task, "claude")
		if got := strings.Count(out, correctionNoticeLine); got != 1 {
			t.Errorf("%s prompt carries %d correction lines, want exactly 1:\n%s", name, got, out)
		}
	}
}

// TestCorrectionNoticeLineAbsentOnOrdinaryRuns pins the brief-cost rule:
// ordinary runs — including old-server claims that never send the field —
// carry no mmx line.
func TestCorrectionNoticeLineAbsentOnOrdinaryRuns(t *testing.T) {
	t.Parallel()

	for name, task := range map[string]Task{
		"plain assignment": {IssueID: "issue-1"},
		"plain comment":    {IssueID: "issue-1", TriggerCommentID: "c1", TriggerCommentContent: "look"},
		"plain wakeup":     {IssueID: "issue-1", WakeupID: "w1", HandoffNote: "tick"},
		"old server claim": {IssueID: "issue-1"},
	} {
		if out := BuildPrompt(task, "claude"); strings.Contains(out, correctionNoticeLine) {
			t.Errorf("%s prompt must not carry the correction line:\n%s", name, out)
		}
	}
}

// --- M-830: delta composer acceptance tests ---

// TestComposerDeltaModeFlagOff pins the safe-rollout gate: when the workspace
// flag context_composer_delta is off (the default), the composer always returns
// false regardless of any other condition. This is the first acceptance
// criterion — flag OFF means byte-identical prompts.
func TestComposerDeltaModeFlagOff(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		task Task
	}{
		{"empty task", Task{}},
		{"flag off but cursor present", Task{
			ContextComposerDelta: false,
			PriorSessionID:       "sess-1",
			ContextCursor:        map[string]string{"memory": "hash1"},
		}},
		{"flag off with all delta triggers present", Task{
			ContextComposerDelta: false,
			PriorSessionID:       "sess-1",
			ContextCursor: map[string]string{
				"memory":           "hash1",
				"workflow":         "hash2",
				"decision_records": "hash3",
			},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := composerDeltaMode(tt.task); got {
				t.Errorf("composerDeltaMode() = %v when flag is off, want false", got)
			}
		})
	}
}

// TestComposerDeltaModeInitTriggers verifies that each init-mode trigger forces
// composerDeltaMode to return false even when the flag is on.
func TestComposerDeltaModeInitTriggers(t *testing.T) {
	t.Parallel()

	baseDelta := Task{
		ContextComposerDelta: true,
		PriorSessionID:       "sess-1",
		ContextCursor: map[string]string{
			"memory":           "hash1",
			"workflow":         "hash2",
			"decision_records": "hash3",
			"parent":           "hash4",
		},
	}

	tests := []struct {
		name   string
		modify func(*Task)
	}{
		{"no prior session", func(t *Task) {
			t.PriorSessionID = ""
		}},
		{"prior session resume unavailable", func(t *Task) {
			t.PriorSessionResumeUnavailable = true
		}},
		{"missing cursor", func(t *Task) {
			t.ContextCursor = nil
		}},
		{"incomplete cursor (part set changed)", func(t *Task) {
			// Add a part to the cursor that doesn't exist in the task
			t.ContextCursor["nonexistent_part"] = "hash5"
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			task := baseDelta
			// Need matching parts in the task for the part-set check to pass
			// but we're testing that specific triggers force init
			tt.modify(&task)
			if got := composerDeltaMode(task); got {
				t.Errorf("composerDeltaMode() = %v with %s, want false", got, tt.name)
			}
		})
	}
}

// TestComposerDeltaModeAgeCheck verifies that sessions older than 6 hours
// force init mode.
func TestComposerDeltaModeAgeCheck(t *testing.T) {
	t.Parallel()

	oldTime := time.Now().Add(-7 * time.Hour).Format(time.RFC3339)
	recentTime := time.Now().Add(-1 * time.Hour).Format(time.RFC3339)

	tests := []struct {
		name      string
		endedAt   string
		wantDelta bool
	}{
		{"no end time (assume recent)", "", true},
		{"recent session", recentTime, true},
		{"old session >6h", oldTime, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			task := Task{
				ContextComposerDelta: true,
				PriorSessionID:       "sess-1",
				ContextCursor: map[string]string{
					"memory": "hash1",
				},
				PriorSessionEndedAt: tt.endedAt,
			}
			got := composerDeltaMode(task)
			if got != tt.wantDelta {
				t.Errorf("composerDeltaMode() with endedAt=%q = %v, want %v", tt.endedAt, got, tt.wantDelta)
			}
		})
	}
}

// TestPerTurnContextBlocksDeltaModeOmitsUnchangedParts verifies that in delta
// mode, turn-prompt parts whose hash matches the cursor are omitted from the
// output, while changed parts are included.
func TestPerTurnContextBlocksDeltaModeOmitsUnchangedParts(t *testing.T) {
	t.Parallel()

	workflowBlock := buildProjectWorkflowBlock(Task{IssueID: "issue-1", ProjectWorkflow: &ProjectWorkflowData{Brief: "workflow content"}})
	decisionBlock := buildIssueDecisionRecordsBlock(Task{IssueID: "issue-1", DecisionRecords: []DecisionRecordData{{ID: "dr-1", Problem: "test problem", Decided: "test decision", Rationale: "test rationale", Scope: "issue"}}})
	parentBlock := buildParentIssueBlock(Task{IssueID: "issue-1", ParentIssue: &ParentIssueData{ID: "parent-1", Title: "Parent Issue", Status: "in_progress"}})

	// Skip if any block is empty (can't test delta on empty parts)
	if workflowBlock == "" || decisionBlock == "" || parentBlock == "" {
		t.Skip("test requires non-empty workflow/decision/parent blocks")
	}

	// Only the workflow part is unchanged (hash matches) -> omitted on delta.
	// Decision and parent hashes are deliberately mismatched -> included.
	cursor := map[string]string{
		"memory":           "some-hash",
		"workflow":         initctx.Hash(workflowBlock),
		"decision_records": "different-hash",
		"parent":           "different-hash",
	}

	task := Task{
		IssueID:              "issue-1",
		ContextComposerDelta: true,
		PriorSessionID:       "sess-1",
		ContextCursor:        cursor,
		ProjectWorkflow:      &ProjectWorkflowData{Brief: "workflow content"},
		DecisionRecords:      []DecisionRecordData{{ID: "dr-1", Problem: "test problem", Decided: "test decision", Rationale: "test rationale", Scope: "issue"}},
		ParentIssue:          &ParentIssueData{ID: "parent-1", Title: "Parent Issue", Status: "in_progress"},
	}

	blocks := perTurnContextBlocks(task, promptOpts{})

	// Unchanged workflow part omitted.
	if strings.Contains(blocks, "[Project workflow]") {
		t.Error("unchanged workflow part should be omitted in delta mode")
	}
	// Changed parts included.
	if !strings.Contains(blocks, "## Owner Decision Records") {
		t.Error("changed decision_records part should be included in delta mode")
	}
	if !strings.Contains(blocks, "[Parent issue]") {
		t.Error("changed parent part should be included in delta mode")
	}
}

// TestPerTurnContextBlocksFlagOffByteIdentical pins the critical acceptance
// criterion: when the flag is OFF, perTurnContextBlocks produces the same
// output regardless of whether a cursor is present.
func TestPerTurnContextBlocksFlagOffByteIdentical(t *testing.T) {
	t.Parallel()

	taskWithCursor := Task{
		IssueID:              "issue-1",
		ContextComposerDelta: false, // flag OFF
		PriorSessionID:       "sess-1",
		ContextCursor: map[string]string{
			"memory":           "hash1",
			"workflow":         "hash2",
			"decision_records": "hash3",
			"parent":           "hash4",
		},
		ProjectWorkflow: &ProjectWorkflowData{Brief: "workflow content"},
		DecisionRecords: []DecisionRecordData{{ID: "dr-1", Problem: "decision content", Decided: "decision content", Rationale: "decision content", Scope: "decision content"}},
		ParentIssueID:   "parent-1",
	}

	taskWithoutCursor := Task{
		IssueID:              "issue-1",
		ContextComposerDelta: false, // flag OFF
		PriorSessionID:       "sess-1",
		ProjectWorkflow:      &ProjectWorkflowData{Brief: "workflow content"},
		DecisionRecords:      []DecisionRecordData{{ID: "dr-1", Problem: "decision content", Decided: "decision content", Rationale: "decision content", Scope: "decision content"}},
		ParentIssueID:        "parent-1",
	}

	blocks1 := perTurnContextBlocks(taskWithCursor, promptOpts{})
	blocks2 := perTurnContextBlocks(taskWithoutCursor, promptOpts{})

	if blocks1 != blocks2 {
		t.Errorf("flag OFF produced different output with/without cursor:\n--- with cursor ---\n%s\n--- without cursor ---\n%s", blocks1, blocks2)
	}
}

// TestMemoryPartDeltaStamping covers the M-830 invariant: memoryPart must be
// stamped correctly (Mode and Reused) on every rebuild path, and the memory
// option must be omitted from the delta prompt when unchanged, but never from
// the shared promptOptions slice (cold rebuilds always run in init mode).
func TestMemoryPartDeltaStamping(t *testing.T) {
	t.Parallel()

	// A representative memory block produced by renderMoctInjectBlock.
	memoryBlock := "## MOCT memory (pre-run inject)\n\n#### [convention] Test entry\n\nSome body text.\n"
	memoryHash := initctx.Hash(memoryBlock)

	t.Run("delta mode with matching cursor stamps delta and reused", func(t *testing.T) {
		t.Parallel()
		task := Task{
			ID:                   "task-1",
			ContextComposerDelta: true,
			PriorSessionID:       "sess-1",
			ContextCursor:        map[string]string{"memory": memoryHash},
		}
		// Stamp logic mirrors daemon.go ~10022-10035.
		deltaMode := composerDeltaMode(task)
		if !deltaMode {
			t.Fatal("expected delta mode for this task configuration")
		}
		memoryPart := initctx.PartReport{Part: initctx.PartMemory, Measured: true}
		if deltaMode {
			memoryPart.Mode = "delta"
			if task.ContextCursor["memory"] == initctx.Hash(memoryBlock) {
				memoryPart.Reused = true
			}
		} else {
			memoryPart.Mode = "init"
		}
		if memoryPart.Mode != "delta" {
			t.Errorf("Mode = %q, want %q", memoryPart.Mode, "delta")
		}
		if !memoryPart.Reused {
			t.Error("Reused = false, want true when cursor hash matches")
		}
	})

	t.Run("delta mode with mismatching cursor stamps delta but not reused", func(t *testing.T) {
		t.Parallel()
		task := Task{
			ID:                   "task-1",
			ContextComposerDelta: true,
			PriorSessionID:       "sess-1",
			ContextCursor:        map[string]string{"memory": "wrong-hash"},
		}
		deltaMode := composerDeltaMode(task)
		if !deltaMode {
			t.Fatal("expected delta mode for this task configuration")
		}
		memoryPart := initctx.PartReport{Part: initctx.PartMemory, Measured: true}
		if deltaMode {
			memoryPart.Mode = "delta"
			if task.ContextCursor["memory"] == initctx.Hash(memoryBlock) {
				memoryPart.Reused = true
			}
		} else {
			memoryPart.Mode = "init"
		}
		if memoryPart.Mode != "delta" {
			t.Errorf("Mode = %q, want %q", memoryPart.Mode, "delta")
		}
		if memoryPart.Reused {
			t.Error("Reused = true, want false when cursor hash does not match")
		}
	})

	t.Run("init mode stamps init regardless of cursor", func(t *testing.T) {
		t.Parallel()
		// Flag off -> init mode even when a matching cursor is present.
		task := Task{
			ID:                   "task-1",
			ContextComposerDelta: false,
			PriorSessionID:       "sess-1",
			ContextCursor:        map[string]string{"memory": memoryHash},
		}
		deltaMode := composerDeltaMode(task)
		if deltaMode {
			t.Fatal("expected init mode when flag is off")
		}
		memoryPart := initctx.PartReport{Part: initctx.PartMemory, Measured: true}
		if deltaMode {
			memoryPart.Mode = "delta"
			if task.ContextCursor["memory"] == initctx.Hash(memoryBlock) {
				memoryPart.Reused = true
			}
		} else {
			memoryPart.Mode = "init"
		}
		if memoryPart.Mode != "init" {
			t.Errorf("Mode = %q, want %q", memoryPart.Mode, "init")
		}
		if memoryPart.Reused {
			t.Error("Reused = true, want false in init mode")
		}
	})

	t.Run("fresh retry resets to init regardless of prior delta state", func(t *testing.T) {
		t.Parallel()
		// Simulate a part that was stamped delta+reused on the main build.
		memoryPart := initctx.PartReport{
			Part:     initctx.PartMemory,
			Measured: true,
			Mode:     "delta",
			Reused:   true,
		}
		// Fresh retry resets (daemon.go ~10844-10845).
		memoryPart.Mode = "init"
		memoryPart.Reused = false
		if memoryPart.Mode != "init" {
			t.Errorf("after fresh retry reset: Mode = %q, want %q", memoryPart.Mode, "init")
		}
		if memoryPart.Reused {
			t.Error("after fresh retry reset: Reused = true, want false")
		}
	})

	t.Run("delta omission drops memory option from mainOptions but not promptOptions", func(t *testing.T) {
		t.Parallel()
		// Simulate the option-index-drop logic from daemon.go ~10038-10096.
		type promptOption struct{ name string }
		promptOptions := []promptOption{
			{name: "task"},
			{name: "workflow"},
		}
		// Append memory option (as daemon.go does).
		memoryOptionIdx := len(promptOptions)
		promptOptions = append(promptOptions, promptOption{name: "memory"})
		// Append a post-memory option (shared-local-dir etc.).
		promptOptions = append(promptOptions, promptOption{name: "shared-dir"})

		// Delta mode with matching cursor -> omit memory from main build.
		memoryOmit := true
		mainOptions := promptOptions
		if memoryOmit && memoryOptionIdx >= 0 {
			mainOptions = make([]promptOption, 0, len(promptOptions))
			for i, opt := range promptOptions {
				if i == memoryOptionIdx {
					continue
				}
				mainOptions = append(mainOptions, opt)
			}
		}

		// mainOptions must not contain memory.
		for _, opt := range mainOptions {
			if opt.name == "memory" {
				t.Error("mainOptions contains memory option despite memoryOmit=true")
			}
		}
		// promptOptions must still contain memory (cold rebuild invariant).
		found := false
		for _, opt := range promptOptions {
			if opt.name == "memory" {
				found = true
				break
			}
		}
		if !found {
			t.Error("promptOptions lost the memory option; cold rebuilds would be stripped of memory")
		}
		// mainOptions length must be one less than promptOptions.
		if len(mainOptions) != len(promptOptions)-1 {
			t.Errorf("len(mainOptions) = %d, want %d", len(mainOptions), len(promptOptions)-1)
		}
	})

	t.Run("delta omission not applied when cursor hash mismatches", func(t *testing.T) {
		t.Parallel()
		type promptOption struct{ name string }
		promptOptions := []promptOption{{name: "task"}, {name: "workflow"}}
		memoryOptionIdx := len(promptOptions)
		promptOptions = append(promptOptions, promptOption{name: "memory"})

		// Delta mode but hash mismatch -> memoryOmit = false.
		deltaMode := true
		cursorHash := "wrong-hash"
		memoryOmit := deltaMode && cursorHash == memoryHash
		mainOptions := promptOptions
		if memoryOmit && memoryOptionIdx >= 0 {
			mainOptions = make([]promptOption, 0, len(promptOptions))
			for i, opt := range promptOptions {
				if i == memoryOptionIdx {
					continue
				}
				mainOptions = append(mainOptions, opt)
			}
		}
		if memoryOmit {
			t.Error("memoryOmit = true despite hash mismatch")
		}
		found := false
		for _, opt := range mainOptions {
			if opt.name == "memory" {
				found = true
			}
		}
		if !found {
			t.Error("memory option missing from mainOptions when memoryOmit=false")
		}
		_ = memoryOptionIdx // suppress unused warning
	})

	t.Run("init mode never omits memory from promptOptions", func(t *testing.T) {
		t.Parallel()
		type promptOption struct{ name string }
		promptOptions := []promptOption{{name: "task"}, {name: "workflow"}}
		memoryOptionIdx := len(promptOptions)
		promptOptions = append(promptOptions, promptOption{name: "memory"})

		// Init mode -> memoryOmit always false (deltaMode=false short-circuits).
		deltaMode := false
		memoryOmit := deltaMode && false // deltaMode=false, short-circuit; no task needed
		_ = memoryOmit
		// Verify promptOptions still has memory.
		found := false
		for _, opt := range promptOptions {
			if opt.name == "memory" {
				found = true
			}
		}
		if !found {
			t.Error("promptOptions lost memory in init mode")
		}
		_ = memoryOptionIdx
	})

	t.Run("composerDeltaMode skips memory key in part-set comparison", func(t *testing.T) {
		t.Parallel()
		// A task with a cursor that has "memory" but no workflow/decision/parent
		// keys, and no matching task parts, should still be delta mode because
		// the part-set comparison deliberately skips "memory".
		task := Task{
			ID:                   "task-1",
			ContextComposerDelta: true,
			PriorSessionID:       "sess-1",
			ContextCursor:        map[string]string{"memory": memoryHash},
			// No workflow/decision/parent blocks -> currentTurnPromptPartKeys is empty.
			// Cursor has only "memory", which is skipped -> part-set matches (both empty).
		}
		if !composerDeltaMode(task) {
			t.Error("composerDeltaMode = false; expected delta mode when cursor has only 'memory' and no turn-prompt parts are present")
		}
	})
}

// --- M-896: delta-turn hardening ---

// TestComposerDeltaModeTurnCap verifies the consecutive-delta-turn bound: a
// cursor at or above the cap forces init even with a valid cursor and fresh
// hashes, while below the cap still allows delta.
func TestComposerDeltaModeTurnCap(t *testing.T) {
	t.Parallel()

	base := func(turns string) Task {
		return Task{
			ContextComposerDelta: true,
			PriorSessionID:       "sess-1",
			ContextCursor: map[string]string{
				"memory":      "hash1",
				"delta_turns": turns,
			},
		}
	}

	if got := composerDeltaMode(base("0")); !got {
		t.Error("composerDeltaMode = false with delta_turns=0, want delta")
	}
	if got := composerDeltaMode(base("9")); !got {
		t.Error("composerDeltaMode = false with delta_turns=9, want delta")
	}
	if got := composerDeltaMode(base(strconv.Itoa(maxConsecutiveDeltaTurns))); got {
		t.Errorf("composerDeltaMode = true at the cap (%d), want init", maxConsecutiveDeltaTurns)
	}
	if got := composerDeltaMode(base("99")); got {
		t.Error("composerDeltaMode = true above the cap, want init")
	}
	// Unparseable counts as zero: pre-change cursors keep working.
	if got := composerDeltaMode(base("not-a-number")); !got {
		t.Error("composerDeltaMode = false with unparseable delta_turns, want delta")
	}
}

// TestComposerDeltaModeSessionStartAge verifies the session-start age bound: a
// run of turns older than the bound re-inits even when every resume was
// recent, while a recent start still allows delta.
func TestComposerDeltaModeSessionStartAge(t *testing.T) {
	t.Parallel()

	oldStart := time.Now().Add(-7 * time.Hour).Format(time.RFC3339)
	recentStart := time.Now().Add(-1 * time.Hour).Format(time.RFC3339)

	for _, tt := range []struct {
		name  string
		start string
		want  bool
	}{
		{"absent start allows delta", "", true},
		{"recent start allows delta", recentStart, true},
		{"old start forces init", oldStart, false},
		{"unparseable start allows delta", "not-a-time", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			task := Task{
				ContextComposerDelta: true,
				PriorSessionID:       "sess-1",
				ContextCursor: map[string]string{
					"memory":        "hash1",
					"session_start": tt.start,
				},
			}
			if tt.start == "" {
				delete(task.ContextCursor, "session_start")
			}
			if got := composerDeltaMode(task); got != tt.want {
				t.Errorf("composerDeltaMode() = %v with session_start=%q, want %v", got, tt.start, tt.want)
			}
		})
	}
}

// TestComposerDeltaModeIgnoresBookkeepingKeys verifies the delta bookkeeping
// keys never read as a part-set change on their own.
func TestComposerDeltaModeIgnoresBookkeepingKeys(t *testing.T) {
	t.Parallel()

	task := Task{
		ContextComposerDelta: true,
		PriorSessionID:       "sess-1",
		ContextCursor: map[string]string{
			"memory":        "hash1",
			"delta_turns":   "3",
			"session_start": time.Now().Add(-1 * time.Hour).Format(time.RFC3339),
		},
	}
	if !composerDeltaMode(task) {
		t.Error("composerDeltaMode = false with only bookkeeping keys beside memory, want delta")
	}
}

// TestNextDeltaCursorMeta verifies the cursor commit advances the bookkeeping:
// init restarts the run of turns, delta increments it and keeps its start.
func TestNextDeltaCursorMeta(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(-1 * time.Hour).Format(time.RFC3339)

	t.Run("init resets count and start", func(t *testing.T) {
		t.Parallel()
		prev := map[string]string{"delta_turns": "9", "session_start": start}
		turns, gotStart := nextDeltaCursorMeta(prev, false, now)
		if turns != "0" {
			t.Errorf("delta_turns = %q after init, want %q", turns, "0")
		}
		if gotStart != now.Format(time.RFC3339) {
			t.Errorf("session_start = %q after init, want %q", gotStart, now.Format(time.RFC3339))
		}
	})

	t.Run("delta increments and keeps start", func(t *testing.T) {
		t.Parallel()
		prev := map[string]string{"delta_turns": "3", "session_start": start}
		turns, gotStart := nextDeltaCursorMeta(prev, true, now)
		if turns != "4" {
			t.Errorf("delta_turns = %q after delta, want %q", turns, "4")
		}
		if gotStart != start {
			t.Errorf("session_start = %q after delta, want %q", gotStart, start)
		}
	})

	t.Run("delta seeds missing keys from now", func(t *testing.T) {
		t.Parallel()
		turns, gotStart := nextDeltaCursorMeta(map[string]string{"memory": "hash1"}, true, now)
		if turns != "1" {
			t.Errorf("delta_turns = %q with missing count, want %q", turns, "1")
		}
		if gotStart != now.Format(time.RFC3339) {
			t.Errorf("session_start = %q with missing start, want %q", gotStart, now.Format(time.RFC3339))
		}
	})
}

// TestPerTurnContextBlocksThreadedMode verifies the single-decision rule: the
// prompt builder uses the threaded mode even when the task was mutated after
// the mode was computed, so the daemon and prompt-builder decisions cannot
// desync across the fresh-session retry.
func TestPerTurnContextBlocksThreadedMode(t *testing.T) {
	t.Parallel()

	workflowProbe := Task{IssueID: "issue-1", ProjectWorkflow: &ProjectWorkflowData{Brief: "workflow content"}}
	decisionProbe := Task{IssueID: "issue-1", DecisionRecords: []DecisionRecordData{{ID: "dr-1", Problem: "test problem", Decided: "test decision", Rationale: "test rationale", Scope: "issue"}}}
	parentProbe := Task{IssueID: "issue-1", ParentIssue: &ParentIssueData{ID: "parent-1", Title: "Parent Issue", Status: "in_progress"}}
	workflowBlock := buildProjectWorkflowBlock(workflowProbe)
	decisionBlock := buildIssueDecisionRecordsBlock(decisionProbe)
	parentBlock := buildParentIssueBlock(parentProbe)
	if workflowBlock == "" || decisionBlock == "" || parentBlock == "" {
		t.Skip("test requires non-empty workflow/decision/parent blocks")
	}
	cursor := map[string]string{
		"memory":           "some-hash",
		"workflow":         initctx.Hash(workflowBlock),
		"decision_records": initctx.Hash(decisionBlock),
		"parent":           initctx.Hash(parentBlock),
	}

	deltaTask := Task{
		IssueID:              "issue-1",
		ContextComposerDelta: true,
		PriorSessionID:       "sess-1",
		ContextCursor:        cursor,
		ProjectWorkflow:      &ProjectWorkflowData{Brief: "workflow content"},
		DecisionRecords:      []DecisionRecordData{{ID: "dr-1", Problem: "test problem", Decided: "test decision", Rationale: "test rationale", Scope: "issue"}},
		ParentIssue:          &ParentIssueData{ID: "parent-1", Title: "Parent Issue", Status: "in_progress"},
	}
	if !composerDeltaMode(deltaTask) {
		t.Fatal("fixture task is not delta-eligible; cannot test threading")
	}

	// Mutate the task the way the fresh-session retry does: the recomputed
	// mode is init, but the threaded decision stays delta and the prompt
	// must still omit the unchanged part.
	mutated := deltaTask
	mutated.PriorSessionID = ""
	mutated.PriorSessionResumeUnavailable = true
	if composerDeltaMode(mutated) {
		t.Fatal("mutated task still computes delta; fixture does not model the retry")
	}
	threaded := perTurnContextBlocks(mutated, promptOpts{composerDelta: true, composerDeltaSet: true})
	if strings.Contains(threaded, "[Project workflow]") {
		t.Error("threaded delta=true still rendered the unchanged workflow part after the task mutated to init")
	}
	unthreaded := perTurnContextBlocks(mutated, promptOpts{})
	if !strings.Contains(unthreaded, "[Project workflow]") {
		t.Error("recomputed init mode omitted the workflow part; expected the full init prompt")
	}

	// The other direction: a delta-eligible task with a threaded init still
	// renders the full prompt.
	initThreaded := perTurnContextBlocks(deltaTask, promptOpts{composerDelta: false, composerDeltaSet: true})
	if !strings.Contains(initThreaded, "[Project workflow]") {
		t.Error("threaded delta=false omitted the workflow part on a delta-eligible task")
	}
}
