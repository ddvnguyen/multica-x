package service

import (
	"encoding/json"
	"strings"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-902: the tier math must stay bounded across the full rescaled grid —
// Scope 1..5, Complexity 1..10 — with (1,1) on every band floor and
// (5,10) on every band ceiling.
func TestDifficultyMathStaysBounded902(t *testing.T) {
	t.Parallel()
	for role, band := range tierQualityBands {
		lo, hi := band[0], band[1]
		for important := 1; important <= 5; important++ {
			for complex := 1; complex <= 10; complex++ {
				if d := taskDifficulty(important, complex); d < 1 || d > 5 {
					t.Errorf("taskDifficulty(%d,%d) = %d, want 1..5", important, complex, d)
				}
				if r := requiredTierQuality(role, important, complex); r < lo || r > hi {
					t.Errorf("requiredTierQuality(%s,%d,%d) = %d, want %d..%d", role, important, complex, r, lo, hi)
				}
			}
		}
		if got := requiredTierQuality(role, 1, 1); got != lo {
			t.Errorf("requiredTierQuality(%s,1,1) = %d, want band floor %d", role, got, lo)
		}
		if got := requiredTierQuality(role, 5, 10); got != hi {
			t.Errorf("requiredTierQuality(%s,5,10) = %d, want band ceiling %d", role, got, hi)
		}
	}
	if got := requiredTierQuality("no-such-role", 5, 10); got != 0 {
		t.Errorf("unknown role = %d, want 0", got)
	}
	// Exact mid-grid pins (also asserted in the DB-backed 423 tests):
	// blend(5,5) = (1 + 4/9)/2 = 0.7222…, so engineer 45+ceil(17·blend) = 58
	// and management 55+ceil(15·blend) = 66.
	if got := requiredTierQuality("engineer", 5, 5); got != 58 {
		t.Errorf("requiredTierQuality(engineer,5,5) = %d, want 58", got)
	}
	if got := requiredTierQuality("management", 5, 5); got != 66 {
		t.Errorf("requiredTierQuality(management,5,5) = %d, want 66", got)
	}
}

// M-902: Normal-5 complexity must not saturate a high min_difficulty gate,
// Extreme-10 must still read as maximal difficulty.
func TestTaskDifficultyComplexityScale902(t *testing.T) {
	t.Parallel()
	if got := taskDifficulty(1, 5); got != 3 {
		t.Errorf("taskDifficulty(1,5) = %d, want 3 (Normal-5 folds to (5+1)/2)", got)
	}
	if got := taskDifficulty(1, 10); got != 5 {
		t.Errorf("taskDifficulty(1,10) = %d, want 5", got)
	}
	if got := taskDifficulty(5, 5); got != 5 {
		t.Errorf("taskDifficulty(5,5) = %d, want 5 (Scope dominates)", got)
	}
	if got := taskDifficulty(1, 1); got != 1 {
		t.Errorf("taskDifficulty(1,1) = %d, want 1", got)
	}
	if got := taskDifficulty(0, 99); got != 5 {
		t.Errorf("taskDifficulty(0,99) = %d, want 5 (clamped)", got)
	}
}

// M-902: select option configs carry deterministic names in axis order, and
// stored values round-trip through the definition's native form.
func TestDifficultySelectRoundTrip902(t *testing.T) {
	t.Parallel()
	for name, wantCount := range map[string]int{"important_level": 5, "complexity": 10} {
		cfg, err := difficultySelectConfig(name)
		if err != nil {
			t.Fatalf("select config %s: %v", name, err)
		}
		def := db.IssueProperty{Name: name, Type: "select", Config: cfg}
		opts, err := parseDifficultySelectOptions(cfg)
		if err != nil {
			t.Fatalf("parse options %s: %v", name, err)
		}
		if len(opts) != wantCount {
			t.Fatalf("%s has %d options, want %d", name, len(opts), wantCount)
		}
		for level := 1; level <= wantCount; level++ {
			raw, err := difficultyStoredValue(def, level)
			if err != nil {
				t.Fatalf("stored value %s/%d: %v", name, level, err)
			}
			var id string
			if err := json.Unmarshal(raw, &id); err != nil || id == "" {
				t.Fatalf("%s/%d stored value %s is not an option-id string", name, level, raw)
			}
			if got, ok := difficultyLevelFromStored(raw, def); !ok || got != level {
				t.Errorf("%s level %d round-trips as %d (ok=%v)", name, level, got, ok)
			}
		}
		// Option names resolve case-insensitively; legacy numbers resolve.
		if got, ok := difficultyLevelFromStored(json.RawMessage(`"normal-5"`), db.IssueProperty{Name: "complexity", Type: "select", Config: mustSelectConfig902(t, "complexity")}); !ok || got != 5 {
			t.Errorf("option name lookup = %d (ok=%v), want 5", got, ok)
		}
		if got, ok := difficultyLevelFromStored(json.RawMessage(`4`), db.IssueProperty{Name: "important_level", Type: "select", Config: mustSelectConfig902(t, "important_level")}); !ok || got != 4 {
			t.Errorf("legacy number on select def = %d (ok=%v), want 4", got, ok)
		}
		if got, ok := difficultyLevelFromStored(json.RawMessage(`7`), db.IssueProperty{Name: "complexity", Type: "number"}); !ok || got != 7 {
			t.Errorf("legacy number on number def = %d (ok=%v), want 7", got, ok)
		}
		if _, ok := difficultyLevelFromStored(json.RawMessage(`11`), db.IssueProperty{Name: "complexity", Type: "number"}); ok {
			t.Errorf("out-of-range 11 on complexity number def must be invalid")
		}
	}
}

func mustSelectConfig902(t *testing.T, name string) []byte {
	t.Helper()
	cfg, err := difficultySelectConfig(name)
	if err != nil {
		t.Fatalf("select config %s: %v", name, err)
	}
	return cfg
}

// M-902: approving a plan freezes the Owner's pre-plan text once, verbatim
// and above the rendered plan, without double-nesting on re-approval.
func TestFreezeOriginalOwnerSpec902(t *testing.T) {
	t.Parallel()
	plan := "## Plan\n\nDo the thing."
	frozen := freezeOriginalOwnerSpec("Owner: fix the login bug.", plan)
	if !strings.HasPrefix(frozen, "## Original Owner Spec / AC\n\nOwner: fix the login bug.\n\n") {
		t.Errorf("frozen spec missing verbatim header/prior text:\n%s", frozen)
	}
	if !strings.HasSuffix(frozen, plan) {
		t.Errorf("rendered plan body lost:\n%s", frozen)
	}
	if got := freezeOriginalOwnerSpec("", plan); got != plan {
		t.Errorf("empty prior description must leave the body untouched, got:\n%s", got)
	}
	reapprovalPrior := "## Original Owner Spec / AC\n\nOld.\n\n<!-- m902:end-frozen-spec -->\n\n## Plan\n\nv1"
	got := freezeOriginalOwnerSpec(reapprovalPrior, plan)
	if !strings.Contains(got, "## Original Owner Spec / AC\n\nOld.") {
		t.Errorf("re-approval must preserve the frozen spec, got:\n%s", got)
	}
	if !strings.HasSuffix(got, plan) {
		t.Errorf("re-approval must swap in the new plan body, got:\n%s", got)
	}
	if strings.Contains(got, "## Plan\n\nv1") {
		t.Errorf("re-approval must replace the stale plan body, got:\n%s", got)
	}
}
