package service

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/dshsession"
)

func TestSummarizeDshEntries_Empty(t *testing.T) {
	stats := summarizeDshEntries(nil)
	if stats.TotalMessages != 0 || stats.TextMessages != 0 || stats.ToolCalls != 0 {
		t.Fatalf("empty stats = %+v, want all zeros", stats)
	}
	if stats.FirstOutputAt.Valid {
		t.Fatalf("empty FirstOutputAt = %v, want invalid", stats.FirstOutputAt)
	}
	if len(stats.ToolCounts) != 0 || len(stats.SkillToolCalls) != 0 || len(stats.CallMCPInputs) != 0 {
		t.Fatalf("empty ToolCounts=%v SkillToolCalls=%v CallMCPInputs=%v, want empty", stats.ToolCounts, stats.SkillToolCalls, stats.CallMCPInputs)
	}
}

func TestSummarizeDshEntries_TranslatedEventsAndCaseInsensitiveSkills(t *testing.T) {
	t0 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Second)
	t2 := t0.Add(10 * time.Second)
	t3 := t0.Add(15 * time.Second)

	events := []dshsession.Event{
		// Earlier tool_result should NOT count as first output.
		{
			Type: "tool/result",
			Seq:  1,
			Time: t0.UnixMilli(),
			Data: json.RawMessage(`{"message":{"role":"tool","toolCallId":"c0","content":[{"type":"text","text":"ok"}]}}`),
		},
		// Zero-timestamp thinking should not override valid earliest output.
		{
			Type: "assistant/message",
			Seq:  2,
			Time: 0,
			Data: json.RawMessage(`{"message":{"role":"assistant","content":[{"type":"reasoning","text":"hmm"}]}}`),
		},
		// Later text message (t2).
		{
			Type: "assistant/message",
			Seq:  3,
			Time: t2.UnixMilli(),
			Data: json.RawMessage(`{"message":{"role":"assistant","content":[{"type":"text","text":"working on it"}]}}`),
		},
		// Earlier tool_use (t1) should become FirstOutputAt even if out of order.
		{
			Type: "tool/call",
			Seq:  4,
			Time: t1.UnixMilli(),
			Data: json.RawMessage(`{"callId":"c1","name":"skill","arguments":"{\"skill\":\"alpha\"}"}`),
		},
		{
			Type: "tool/call",
			Seq:  5,
			Time: t3.UnixMilli(),
			Data: json.RawMessage(`{"callId":"c2","name":"Skill","arguments":{"name":"beta"}}`),
		},
		{
			Type: "tool/call",
			Seq:  6,
			Time: t3.UnixMilli(),
			Data: json.RawMessage(`{"callId":"c3","name":"SKILL","arguments":"{\"command\":\"alpha\"}"}`),
		},
		{
			Type: "tool/call",
			Seq:  7,
			Time: t3.UnixMilli(),
			Data: json.RawMessage(`{"callId":"c4","name":"mcp__github__list_issues","arguments":"{}"}`),
		},
		{
			Type: "tool/call",
			Seq:  8,
			Time: t3.UnixMilli(),
			Data: json.RawMessage(`{"callId":"c5","name":"bash","arguments":"{\"command\":\"multica skill catalog load gamma --output json\"}"}`),
		},
		{
			Type: "tool/call",
			Seq:  9,
			Time: t3.UnixMilli(),
			Data: json.RawMessage(`{"callId":"c6","name":"read_file","arguments":"{\"path\":\"/work/.agents/skills/delta/SKILL.md\"}"}`),
		},
	}

	entries := dshsession.Translate(events)
	stats := summarizeDshEntries(entries)

	if stats.TotalMessages != 9 {
		t.Fatalf("TotalMessages = %d, want 9", stats.TotalMessages)
	}
	if stats.TextMessages != 1 {
		t.Fatalf("TextMessages = %d, want 1", stats.TextMessages)
	}
	if stats.ToolCalls != 6 {
		t.Fatalf("ToolCalls = %d, want 6", stats.ToolCalls)
	}
	if !stats.FirstOutputAt.Valid || !stats.FirstOutputAt.Time.Equal(t1) {
		t.Fatalf("FirstOutputAt = %+v, want %v", stats.FirstOutputAt, t1)
	}
	if stats.ToolCounts["skill"] != 1 || stats.ToolCounts["Skill"] != 1 || stats.ToolCounts["SKILL"] != 1 || stats.ToolCounts["mcp__github__list_issues"] != 1 {
		t.Fatalf("ToolCounts = %+v, unexpected counts", stats.ToolCounts)
	}

	skills, missing := extractSkillNamesFromToolCallsWithMissing(stats.SkillToolCalls)
	if missing {
		t.Fatalf("unexpected missing input flag")
	}
	if !slices.Equal(skills, []string{"alpha", "beta", "delta", "gamma"}) {
		t.Fatalf("skills = %v, want [alpha beta delta gamma]", skills)
	}
}
