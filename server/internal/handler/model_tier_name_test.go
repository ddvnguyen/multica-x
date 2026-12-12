package handler

import (
	"strings"
	"testing"
)

func TestValidateTierName(t *testing.T) {
	for _, ok := range []string{"fast", "tier-1", "muse-ember-1.1-free", "a_b", "x|y", "m(1)", "m[1]", strings.Repeat("a", 40)} {
		if err := validateTierName(ok); err != nil {
			t.Errorf("validateTierName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "Fast", ".a", "-a", "_a", "a b", "a#b", strings.Repeat("a", 41)} {
		if err := validateTierName(bad); err == nil {
			t.Errorf("validateTierName(%q) = nil, want error", bad)
		}
	}
}
