package agent

import "testing"

// subagentTestSpawnedSource is the thread source Codex attaches to a native
// spawnAgent child thread. Only this shape is tracked as a subagent.
func subagentTestSpawnedSource() map[string]any {
	return map[string]any{
		"subAgent": map[string]any{
			"thread_spawn": map[string]any{},
		},
	}
}

func subagentTestActiveCount(c *codexClient) int {
	c.childMu.Lock()
	defer c.childMu.Unlock()
	return c.activeChildCountLocked()
}

func subagentTestChild(c *codexClient, id string) *codexChildThread {
	c.childMu.Lock()
	defer c.childMu.Unlock()
	return c.childThreads[id]
}

func subagentTestFinishParent(c *codexClient) (bool, bool) {
	c.childMu.Lock()
	defer c.childMu.Unlock()
	return c.finishParentTurnIfReadyLocked()
}

func TestCodexSubagentThreadSourceIsSpawned(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		source any
		want   bool
	}{
		{name: "nil source", source: nil, want: false},
		{name: "string source", source: "thread_spawn", want: false},
		{name: "empty object", source: map[string]any{}, want: false},
		{name: "subAgent not an object", source: map[string]any{"subAgent": "thread_spawn"}, want: false},
		{name: "subAgent without thread_spawn", source: map[string]any{"subAgent": map[string]any{"other": true}}, want: false},
		{name: "memory consolidation", source: map[string]any{"subAgent": map[string]any{"memory_consolidation": map[string]any{}}}, want: false},
		{name: "thread spawn", source: subagentTestSpawnedSource(), want: true},
		{name: "thread spawn with nil value", source: map[string]any{"subAgent": map[string]any{"thread_spawn": nil}}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := codexThreadSourceIsSpawnedSubagent(tt.source); got != tt.want {
				t.Fatalf("codexThreadSourceIsSpawnedSubagent(%#v) = %v, want %v", tt.source, got, tt.want)
			}
		})
	}
}

func TestCodexSubagentChildTrackingAndReset(t *testing.T) {
	t.Parallel()

	c := &codexClient{}
	if c.hadSubagentThreads() {
		t.Fatal("fresh client reports spawned subagent threads")
	}
	if got := subagentTestActiveCount(c); got != 0 {
		t.Fatalf("fresh client active child count = %d, want 0", got)
	}

	c.childMu.Lock()
	child := c.trackChildThreadLocked("child-1", "thr_main", true)
	c.childMu.Unlock()
	if child == nil {
		t.Fatal("trackChildThreadLocked returned nil for a new child")
	}
	if child.parentID != "thr_main" || !child.active || child.done {
		t.Fatalf("new active child = %+v, want parent thr_main, active, not done", child)
	}
	if !c.hadSubagentThreads() {
		t.Fatal("registering a child must mark subagentSpawned")
	}
	if got := subagentTestActiveCount(c); got != 1 {
		t.Fatalf("active child count = %d, want 1", got)
	}

	c.childMu.Lock()
	idleChild := c.trackChildThreadLocked("child-2", "thr_main", false)
	emptyID := c.trackChildThreadLocked("", "thr_main", true)
	selfParent := c.trackChildThreadLocked("child-3", "child-3", true)
	c.childMu.Unlock()
	if idleChild == nil || idleChild.active || idleChild.done {
		t.Fatalf("inactive child = %+v, want registered but not active", idleChild)
	}
	if emptyID != nil || selfParent != nil {
		t.Fatalf("expected nil for empty id or self-parent, got %+v and %+v", emptyID, selfParent)
	}
	if got := subagentTestActiveCount(c); got != 1 {
		t.Fatalf("active child count after registering an idle child = %d, want 1", got)
	}

	c.childMu.Lock()
	c.parentTurnPending = true
	c.parentTurnAborted = true
	c.childMu.Unlock()
	c.resetChildThreads()

	if c.hadSubagentThreads() {
		t.Fatal("resetChildThreads left subagentSpawned set")
	}
	if got := subagentTestActiveCount(c); got != 0 {
		t.Fatalf("active child count after reset = %d, want 0", got)
	}
	func() {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		if c.childThreads != nil || c.parentTurnPending || c.parentTurnAborted {
			t.Fatalf("resetChildThreads left state behind: threads=%v pending=%v aborted=%v",
				c.childThreads, c.parentTurnPending, c.parentTurnAborted)
		}
	}()
}

func TestCodexSubagentChildStatusUpdates(t *testing.T) {
	t.Parallel()

	c := &codexClient{}
	c.childMu.Lock()
	child := c.trackChildThreadLocked("child-1", "thr_main", true)
	child.finalAnswer = "child answer"
	c.childMu.Unlock()

	id, answer, settled := func() (string, string, bool) {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		return c.updateChildThreadStatusLocked("child-1", "completed")
	}()
	if id != "child-1" || answer != "child answer" || !settled {
		t.Fatalf("first terminal transition = (%q, %q, %v), want (child-1, child answer, true)", id, answer, settled)
	}

	id, answer, settled = func() (string, string, bool) {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		return c.updateChildThreadStatusLocked("child-1", "completed")
	}()
	if id != "" || answer != "" || settled {
		t.Fatalf("second terminal transition = (%q, %q, %v), want no answer", id, answer, settled)
	}

	// An active status reopens the answer slot so a resumed child can settle
	// again with a fresh answer.
	id, answer, settled = func() (string, string, bool) {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		return c.updateChildThreadStatusLocked("child-1", "running")
	}()
	if id != "" || answer != "" || settled {
		t.Fatalf("active status transition = (%q, %q, %v), want no settlement", id, answer, settled)
	}
	func() {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		child := c.childThreads["child-1"]
		if child == nil {
			t.Fatal("child disappeared after reactivation")
		}
		if !child.active || child.done || child.finalAnswer != "" || child.answerSent {
			t.Fatalf("reactivated child = %+v, want active, not done, empty answer slot", child)
		}
	}()

	for _, status := range []string{"pendingInit", "active"} {
		c.childMu.Lock()
		c.childThreads["child-1"].finalAnswer = "answer for " + status
		c.childMu.Unlock()
		id, answer, settled = func() (string, string, bool) {
			c.childMu.Lock()
			defer c.childMu.Unlock()
			return c.updateChildThreadStatusLocked("child-1", status)
		}()
		if id != "" || answer != "" || settled {
			t.Fatalf("active status %q = (%q, %q, %v), want no settlement", status, id, answer, settled)
		}
	}

	id, answer, settled = func() (string, string, bool) {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		return c.updateChildThreadStatusLocked("missing-child", "completed")
	}()
	if id != "" || answer != "" || settled {
		t.Fatalf("unknown child = (%q, %q, %v), want no settlement", id, answer, settled)
	}

	c.childMu.Lock()
	c.trackChildThreadLocked("child-no-answer", "thr_main", true)
	c.childMu.Unlock()
	id, answer, settled = func() (string, string, bool) {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		return c.updateChildThreadStatusLocked("child-no-answer", "completed")
	}()
	if id != "" || answer != "" || settled {
		t.Fatalf("terminal child without an answer = (%q, %q, %v), want no settlement", id, answer, settled)
	}
}

func TestCodexSubagentParentTurnFinish(t *testing.T) {
	t.Parallel()

	c := &codexClient{}
	if notify, aborted := subagentTestFinishParent(c); notify || aborted {
		t.Fatalf("finish without a pending parent turn = (%v, %v), want (false, false)", notify, aborted)
	}

	c.childMu.Lock()
	c.parentTurnPending = true
	c.trackChildThreadLocked("child-1", "thr_main", true)
	c.childMu.Unlock()
	if notify, aborted := subagentTestFinishParent(c); notify || aborted {
		t.Fatalf("finish with an active child = (%v, %v), want (false, false)", notify, aborted)
	}

	c.childMu.Lock()
	child := c.childThreads["child-1"]
	child.active = false
	child.done = true
	c.childMu.Unlock()
	notify, aborted := subagentTestFinishParent(c)
	if !notify || aborted {
		t.Fatalf("finish after children settle = (%v, %v), want (true, false)", notify, aborted)
	}
	if pending, abortFlag := func() (bool, bool) {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		return c.parentTurnPending, c.parentTurnAborted
	}(); pending || abortFlag {
		t.Fatalf("finish left pending flags set: pending=%v aborted=%v", pending, abortFlag)
	}

	c.childMu.Lock()
	c.parentTurnPending = true
	c.parentTurnAborted = true
	c.childMu.Unlock()
	notify, aborted = subagentTestFinishParent(c)
	if !notify || !aborted {
		t.Fatalf("finish of an aborted parent turn = (%v, %v), want (true, true)", notify, aborted)
	}
	func() {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		if c.parentTurnPending || c.parentTurnAborted {
			t.Fatal("finish left pending flags set after aborted turn")
		}
	}()
}

func TestCodexSubagentObserveThreadStarted(t *testing.T) {
	t.Parallel()

	c := &codexClient{}
	c.setThreadID("thr_main")

	tests := []struct {
		name        string
		params      map[string]any
		wantTracked bool
		wantActive  bool
	}{
		{
			name: "active child of main thread",
			params: map[string]any{"thread": map[string]any{
				"id": "child-1", "parentThreadId": "thr_main",
				"source": subagentTestSpawnedSource(), "status": map[string]any{"type": "running"},
			}},
			wantTracked: true,
			wantActive:  true,
		},
		{
			name: "initially idle child starts settled",
			params: map[string]any{"thread": map[string]any{
				"id": "child-1", "parentThreadId": "thr_main",
				"source": subagentTestSpawnedSource(), "status": map[string]any{"type": "idle"},
			}},
			wantTracked: true,
			wantActive:  false,
		},
		{
			name: "untracked parent",
			params: map[string]any{"thread": map[string]any{
				"id": "child-1", "parentThreadId": "thr_other",
				"source": subagentTestSpawnedSource(), "status": map[string]any{"type": "running"},
			}},
		},
		{
			name: "memory consolidation source",
			params: map[string]any{"thread": map[string]any{
				"id": "child-1", "parentThreadId": "thr_main",
				"source": map[string]any{"subAgent": map[string]any{"memory_consolidation": map[string]any{}}},
			}},
		},
		{
			name:   "missing thread",
			params: map[string]any{},
		},
		{
			name: "missing parent",
			params: map[string]any{"thread": map[string]any{
				"id": "child-1", "source": subagentTestSpawnedSource(),
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c.resetChildThreads()
			if got := c.observeThreadStarted(tt.params); got != tt.wantTracked {
				t.Fatalf("observeThreadStarted = %v, want %v", got, tt.wantTracked)
			}
			child := subagentTestChild(c, "child-1")
			if !tt.wantTracked {
				if child != nil {
					t.Fatalf("untracked notification registered a child: %+v", child)
				}
				return
			}
			if child == nil {
				t.Fatal("tracked notification did not register a child")
			}
			if child.parentID != "thr_main" {
				t.Fatalf("child parent = %q, want thr_main", child.parentID)
			}
			if child.active != tt.wantActive || child.done != !tt.wantActive {
				t.Fatalf("child active=%v done=%v, want active=%v done=%v",
					child.active, child.done, tt.wantActive, !tt.wantActive)
			}
			if got := subagentTestActiveCount(c); got != subagentTestBoolToInt(tt.wantActive) {
				t.Fatalf("active child count = %d, want %d", got, subagentTestBoolToInt(tt.wantActive))
			}
		})
	}
}

func subagentTestBoolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func subagentTestStartActiveChild(t *testing.T, c *codexClient, id string) {
	t.Helper()
	params := map[string]any{"thread": map[string]any{
		"id": id, "parentThreadId": "thr_main",
		"source": subagentTestSpawnedSource(), "status": map[string]any{"type": "running"},
	}}
	if !c.observeThreadStarted(params) {
		t.Fatalf("observeThreadStarted did not track child %q", id)
	}
}

func subagentTestRecordChildAnswer(t *testing.T, c *codexClient, id, text string) {
	t.Helper()
	params := map[string]any{
		"threadId": id,
		"item": map[string]any{
			"type": "agentMessage", "text": text, "phase": "final_answer",
		},
	}
	if !c.observeChildNotification("item/completed", params) {
		t.Fatalf("item/completed for tracked child %q was not consumed", id)
	}
	child := subagentTestChild(c, id)
	if child == nil || child.finalAnswer != text || child.lastPhase != "final_answer" {
		t.Fatalf("child %q did not record final answer, got %+v", id, child)
	}
}

func TestCodexSubagentNotificationsSettleChildren(t *testing.T) {
	t.Parallel()

	c := &codexClient{}
	c.setThreadID("thr_main")

	type output struct{ id, text string }
	var outputs []output
	var doneCalls []bool
	c.onSubagentOutput = func(id, text string) {
		outputs = append(outputs, output{id: id, text: text})
	}
	c.onTurnDone = func(aborted bool) {
		doneCalls = append(doneCalls, aborted)
	}

	for _, id := range []string{"child-a", "child-b"} {
		subagentTestStartActiveChild(t, c, id)
		subagentTestRecordChildAnswer(t, c, id, "answer-"+id)
	}
	c.childMu.Lock()
	c.parentTurnPending = true
	c.childMu.Unlock()

	// Settling one child emits its answer but must not finish the parent turn
	// while the other child is still active.
	if !c.observeChildNotification("thread/status/changed", map[string]any{
		"threadId": "child-a",
		"status":   map[string]any{"type": "completed"},
	}) {
		t.Fatal("thread/status/changed for a tracked child was not consumed")
	}
	if len(outputs) != 1 || outputs[0] != (output{id: "child-a", text: "answer-child-a"}) {
		t.Fatalf("outputs after first settle = %+v, want child-a's answer", outputs)
	}
	if len(doneCalls) != 0 {
		t.Fatalf("onTurnDone called with a child still active: %v", doneCalls)
	}

	// A duplicate terminal notification must not emit the answer twice.
	if !c.observeChildNotification("thread/status/changed", map[string]any{
		"threadId": "child-a",
		"status":   map[string]any{"type": "completed"},
	}) {
		t.Fatal("duplicate thread/status/changed was not consumed")
	}
	if len(outputs) != 1 {
		t.Fatalf("duplicate terminal notification emitted %d outputs, want 1", len(outputs))
	}

	// The last child settles through turn/completed and releases the parent.
	if !c.observeChildNotification("turn/completed", map[string]any{
		"threadId": "child-b",
		"turn":     map[string]any{"status": "completed"},
	}) {
		t.Fatal("turn/completed for a tracked child was not consumed")
	}
	if len(outputs) != 2 || outputs[1] != (output{id: "child-b", text: "answer-child-b"}) {
		t.Fatalf("outputs after final settle = %+v, want both child answers", outputs)
	}
	if len(doneCalls) != 1 || doneCalls[0] {
		t.Fatalf("onTurnDone calls = %v, want one call with aborted=false", doneCalls)
	}
	if pending := func() bool {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		return c.parentTurnPending
	}(); pending {
		t.Fatal("parent turn still pending after all children settled")
	}
}

func TestCodexSubagentParentTurnDefersUntilChildrenSettle(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestCodexClient(t)
	c.notificationProtocol = "raw"
	c.setThreadID("thr_main")

	var doneCalls int
	var foldedAnswers []string
	c.onTurnDone = func(bool) { doneCalls++ }
	c.onSubagentOutput = func(_, text string) { foldedAnswers = append(foldedAnswers, text) }

	// A child thread started before the parent finishes keeps the turn open.
	c.handleLine(`{"jsonrpc":"2.0","method":"thread/started","params":{"thread":{"id":"child-1","parentThreadId":"thr_main","source":{"subAgent":{"thread_spawn":{}}},"status":{"type":"running"}}}}`)
	c.handleLine(`{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"child-1","item":{"type":"agentMessage","text":"child deliverable","phase":"final_answer"}}}`)
	c.handleLine(`{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr_main","turn":{"id":"turn-main","status":"completed"}}}`)

	if doneCalls != 0 {
		t.Fatalf("parent onTurnDone fired while child was active: %d calls", doneCalls)
	}
	if pending := func() bool {
		c.childMu.Lock()
		defer c.childMu.Unlock()
		return c.parentTurnPending
	}(); !pending {
		t.Fatal("parent turn was not deferred")
	}

	c.handleLine(`{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"child-1","turn":{"id":"turn-child","status":"completed"}}}`)

	if len(foldedAnswers) != 1 || foldedAnswers[0] != "child deliverable" {
		t.Fatalf("folded child answers = %v, want [child deliverable]", foldedAnswers)
	}
	if doneCalls != 1 {
		t.Fatalf("parent onTurnDone calls after child settled = %d, want 1", doneCalls)
	}
}

func TestCodexSubagentAnswersAppendToDeliverable(t *testing.T) {
	t.Parallel()

	t.Run("empty text is ignored", func(t *testing.T) {
		s := codexOutputSelection{}
		s.appendSubagentAnswer("   ")
		if s.finalAnswer != "" || s.finalAnswerObserved {
			t.Fatalf("empty subagent answer changed the selection: %+v", s)
		}
	})

	t.Run("first and later answers", func(t *testing.T) {
		s := codexOutputSelection{}
		s.appendSubagentAnswer("first child")
		if s.finalAnswer != "first child" || !s.finalAnswerObserved {
			t.Fatalf("first subagent answer = %+v, want first child", s)
		}
		s.appendSubagentAnswer("second child")
		if s.finalAnswer != "first child\n\nsecond child" {
			t.Fatalf("combined subagent answers = %q, want %q", s.finalAnswer, "first child\n\nsecond child")
		}
	})

	t.Run("trailing newline is normalized", func(t *testing.T) {
		s := codexOutputSelection{finalAnswer: "first child\n"}
		s.appendSubagentAnswer("second child")
		if s.finalAnswer != "first child\n\nsecond child" {
			t.Fatalf("combined subagent answers = %q, want %q", s.finalAnswer, "first child\n\nsecond child")
		}
	})
}
