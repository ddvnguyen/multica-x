package service

import (
	"context"
	"strconv"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestMmxRunScoringOnByDefaultAndKillSwitch(t *testing.T) {
	ctx := context.Background()
	provider := featureflag.NewStaticProvider()
	flags := featureflag.NewService(provider)
	if !featureflags.MmxRunScoringEnabled(ctx, flags) {
		t.Fatal("expected mmx_run_scoring on by default")
	}
	svc := &MmxRunScoringService{FeatureFlags: flags}
	if !svc.Enabled(ctx) {
		t.Fatal("service should report enabled by default")
	}
	// explicit kill-switch -> off
	provider.Set(featureflags.MmxRunScoring, featureflag.Rule{Default: false})
	if featureflags.MmxRunScoringEnabled(ctx, flags) {
		t.Fatal("expected mmx_run_scoring off when explicitly disabled")
	}
	if svc.Enabled(ctx) {
		t.Fatal("service should report disabled when flag off")
	}
	// nil flags -> off (harness compatibility)
	if featureflags.MmxRunScoringEnabled(ctx, nil) {
		t.Fatal("nil flags should resolve to off")
	}
}

func TestMmxRunScoringOnWhenEnabled(t *testing.T) {
	ctx := context.Background()
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxRunScoring, featureflag.Rule{Default: true})
	flags := featureflag.NewService(provider)
	if !featureflags.MmxRunScoringEnabled(ctx, flags) {
		t.Fatal("expected on when default true")
	}
	svc := &MmxRunScoringService{FeatureFlags: flags}
	if !svc.Enabled(ctx) {
		t.Fatal("service should report enabled")
	}
}

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }
func boolPtr(v bool) *bool        { return &v }

func TestMmxGoldenVectors(t *testing.T) {
	vectors, err := LoadMmxGoldenVectors("testdata/mmx_run_score_golden.json")
	if err != nil {
		t.Fatalf("load golden vectors: %v", err)
	}
	if len(vectors) == 0 {
		t.Fatal("no golden vectors")
	}
	for _, v := range vectors {
		got := ScoreRun(v.Input.ToScoreInput())
		if !sameIntPtr(got.Raw, v.Want.Raw) || !sameIntPtr(got.Expected, v.Want.Expected) ||
			!sameIntPtr(got.Lift, v.Want.Lift) || !sameIntPtr(got.ModelAdj, v.Want.ModelAdj) ||
			got.Fit != v.Want.Fit {
			t.Errorf("%s: got raw=%s exp=%s lift=%s adj=%s fit=%q; want raw=%s exp=%s lift=%s adj=%s fit=%q",
				v.Name, fmtPtr(got.Raw), fmtPtr(got.Expected), fmtPtr(got.Lift), fmtPtr(got.ModelAdj), got.Fit,
				fmtPtr(v.Want.Raw), fmtPtr(v.Want.Expected), fmtPtr(v.Want.Lift), fmtPtr(v.Want.ModelAdj), v.Want.Fit)
		}
	}
}

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func fmtPtr(p *int) string {
	if p == nil {
		return "NULL"
	}
	return strconv.Itoa(*p)
}

func TestComputeIntakeTiers(t *testing.T) {
	cases := []struct {
		ac, files int
		want      string
	}{
		{0, 1, "C1"},  // score 0.5
		{1, 0, "C1"},  // score 1.5
		{2, 0, "C2"},  // score 3
		{4, 0, "C3"},  // score 6
		{7, 0, "C4"},  // score 10.5
		{12, 2, "C5"}, // score 19
	}
	for _, c := range cases {
		in := ComputeIntake("issue", "backend", c.ac, c.files, []string{"multica-x"})
		if in.ComplexityTier != c.want {
			t.Errorf("ac=%d files=%d: tier %q, want %q", c.ac, c.files, in.ComplexityTier, c.want)
		}
	}
}

func TestComputeIntakeNoScopeHasNoTier(t *testing.T) {
	in := ComputeIntake("issue", "", 0, 0, nil)
	if in.ComplexityTier != "" {
		t.Fatalf("empty scope must not produce a tier, got %q", in.ComplexityTier)
	}
	if in.ExpectedEffTokens != nil {
		t.Fatal("expected_eff_tokens must stay NULL before a baseline exists")
	}
}

func TestIntakeBudgetsFromDesignTable(t *testing.T) {
	in := IntakeForTier("C4", "issue", "backend", 0, 0, nil)
	if in.ExpectedWorktimeMin != 90 || in.ExpectedTurns != 50 || in.ExpectedHandoffs != 2 {
		t.Fatalf("C4 budgets: worktime=%v turns=%v handoffs=%v", in.ExpectedWorktimeMin, in.ExpectedTurns, in.ExpectedHandoffs)
	}
	if in.ExpectedEffTokens != nil {
		t.Fatal("expected_eff_tokens must be NULL")
	}
	if IntakeForTier("C9", "issue", "", 0, 0, nil).ComplexityTier != "" {
		t.Fatal("unknown tier must not be accepted")
	}
}

func TestEffectiveTokensWeights(t *testing.T) {
	// 100 + 4*10 + 1.25*20 + 0.10*200 = 185
	if got := EffectiveTokens(100, 10, 200, 20); got != 185 {
		t.Fatalf("effective tokens = %d, want 185", got)
	}
}

func TestScoreRunUnsourcedStaysNull(t *testing.T) {
	out := ScoreRun(ScoreInput{Tier: "C2", Outcome: "clean_pass"})
	if out.Raw == nil || *out.Raw != 100 {
		t.Fatalf("outcome-only raw = %v, want 100 (renormalized)", fmtPtr(out.Raw))
	}
	if out.Expected != nil || out.Lift != nil || out.ModelAdj != nil {
		t.Fatal("no model quality must leave expected/lift/model_adj NULL")
	}
}

func TestScoreRunInfraIsNull(t *testing.T) {
	out := ScoreRun(ScoreInput{Tier: "C1", Outcome: "clean_pass", Infra: true})
	if out.Raw != nil || out.Fit != "" {
		t.Fatal("infra runs must not carry a harness score")
	}
}

func TestRetroAdjustClamp(t *testing.T) {
	if got := RetroAdjust(0, -50); got != -30 {
		t.Fatalf("low clamp = %d", got)
	}
	if got := RetroAdjust(0, 50); got != 10 {
		t.Fatalf("high clamp = %d", got)
	}
}

func TestRetroApplyKeepsBaseSeparate(t *testing.T) {
	base := 80
	adj := RetroAdjust(0, 5)
	if got := RetroApply(base, adj); got != 85 {
		t.Fatalf("RetroApply(80,5) = %d", got)
	}
	if base != 80 {
		t.Fatal("base mutated")
	}
	if got := RetroApply(5, -30); got != 0 {
		t.Fatalf("floor = %d", got)
	}
}

func TestFastPathFor(t *testing.T) {
	if !FastPathFor("C1", false) || !FastPathFor("C3", true) {
		t.Fatal("C1 and infra take the fast path")
	}
	if FastPathFor("C3", false) {
		t.Fatal("C3 clean run is not fast path")
	}
}

func TestExtractSkillNamesFromInputs(t *testing.T) {
	inputs := [][]byte{
		[]byte(`{"skill":"zeta"}`),
		[]byte(`{"name":"alpha"}`),
		[]byte(`{"command":"beta"}`),
		[]byte(`{"id":"gamma"}`),
		[]byte(`{"skill":"alpha","name":"ignored"}`),
		[]byte(`{"skill":"   "}`),
		[]byte(`not-json`),
	}
	got := extractSkillNamesFromInputs(inputs)
	want := []string{"alpha", "beta", "gamma", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("extractSkillNamesFromInputs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("extractSkillNamesFromInputs[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestMmxProviderHasObservableSkillLoads(t *testing.T) {
	cases := []struct {
		provider string
		want     bool
	}{
		{"claude", true},
		{"CLAUDE", true},
		{"codebuddy", true},
		{"dsh", true},
		{"antigravity", true},
		{"opencode", true},
		{"freebuff", false},
		{"unknown", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := mmxProviderHasObservableSkillLoads(tc.provider); got != tc.want {
			t.Errorf("mmxProviderHasObservableSkillLoads(%q) = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

func TestMmxProviderHasObservableMCPCalls(t *testing.T) {
	cases := []struct {
		provider string
		want     bool
	}{
		{"claude", true},
		{"codebuddy", true},
		{"dsh", true},
		{"antigravity", true},
		{"opencode", false},
		{"freebuff", false},
		{"unknown", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := mmxProviderHasObservableMCPCalls(tc.provider); got != tc.want {
			t.Errorf("mmxProviderHasObservableMCPCalls(%q) = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

func TestExtractSkillNamesFromToolCalls(t *testing.T) {
	calls := []mmxSkillToolCall{
		{Tool: "Skill", Input: []byte(`{"skill":"mmx"}`)},
		{Tool: "skill", Input: []byte(`{"name":"tdd"}`)},
		{Tool: "Bash", Input: []byte(`{"command":"multica skill catalog load planning-gate --output json"}`)},
		{Tool: "run_terminal_command", Input: []byte(`{"command":"\"$MULTICA_CLI_PATH\" skill catalog load diagnose-problem --output json"}`)},
		{Tool: "run_command", Input: []byte(`{"CommandLine":"\"$MULTICA_CLI_PATH\" skill catalog load mmx-lifecycle --output json && multica skill catalog load mmx"}`)},
		{Tool: "bash", Input: []byte(`{"cmd":"multica skill catalog load <name> --output json"}`)},
		{Tool: "Read", Input: []byte(`{"file_path":"/work/.agents/skills/code-review/SKILL.md"}`)},
		{Tool: "read_file", Input: []byte(`{"Path":"/mnt/ws/.agents/skills/pr/SKILL.md"}`)},
		{Tool: "read_files", Input: []byte(`{"paths":[{"path":"/mnt/ws/.agents/skills/mmx-thinking/SKILL.md"},{"path":"/mnt/ws/README.md"}]}`)},
		{Tool: "read", Input: []byte(`{"path":"/tmp/not-a-skill.md"}`)},
	}
	got, missing := extractSkillNamesFromToolCallsWithMissing(calls)
	if missing {
		t.Fatalf("unexpected missing input flag")
	}
	want := []string{"code-review", "diagnose-problem", "mmx", "mmx-lifecycle", "mmx-thinking", "planning-gate", "pr", "tdd"}
	if len(got) != len(want) {
		t.Fatalf("extractSkillNamesFromToolCalls = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("extractSkillNamesFromToolCalls[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if empty := extractSkillNamesFromToolCalls(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("empty call slice must return non-nil empty slice, got %#v", empty)
	}
}

func TestExtractSkillNamesFromToolCallsWithMissing(t *testing.T) {
	got, missing := extractSkillNamesFromToolCallsWithMissing([]mmxSkillToolCall{
		{Tool: "run_command", Input: nil},
		{Tool: "read_file", Input: []byte(`{}`)},
	})
	if !missing {
		t.Fatal("expected missing=true for empty/null tool inputs")
	}
	if len(got) != 0 {
		t.Fatalf("expected no names, got %v", got)
	}
}

func TestExtractMCPServersFromCallMCPToolInputs(t *testing.T) {
	got, missing := extractMCPServersFromCallMCPToolInputs([][]byte{
		[]byte(`{"ServerName":"multica","ToolName":"ask"}`),
		[]byte(`{"ServerName":"moct","ToolName":"memory_search"}`),
		[]byte(`{"ServerName":"multica","ToolName":"plan"}`),
	})
	if missing {
		t.Fatal("unexpected missing=true")
	}
	want := []string{"moct", "multica"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, miss := extractMCPServersFromCallMCPToolInputs([][]byte{[]byte(`{}`)}); !miss {
		t.Fatal("expected missing=true for empty call_mcp_tool input")
	}
}
