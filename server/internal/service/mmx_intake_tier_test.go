package service

import "testing"

// Review item 2: complexity 1-2→C1, 3-4→C2 … 9-10→C5.
func TestComplexityTierFromLevel(t *testing.T) {
	cases := map[int]string{
		1: "C1", 2: "C1",
		3: "C2", 4: "C2",
		5: "C3", 6: "C3",
		7: "C4", 8: "C4",
		9: "C5", 10: "C5",
	}
	for level, want := range cases {
		if got := ComplexityTierFromLevel(level); got != want {
			t.Errorf("ComplexityTierFromLevel(%d) = %q, want %q", level, got, want)
		}
	}
}
