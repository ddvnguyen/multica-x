package service

import (
	"testing"
	"time"
)

func TestTierModelNotFoundStrikeCooldown(t *testing.T) {
	cases := []struct {
		strikes int32
		want    time.Duration
	}{
		{0, 15 * time.Minute},
		{1, 15 * time.Minute},
		{2, time.Hour},
		{3, 6 * time.Hour},
		{4, 24 * time.Hour},
		{9, 24 * time.Hour},
	}
	for _, tc := range cases {
		if got := tierModelNotFoundStrikeCooldown(tc.strikes); got != tc.want {
			t.Fatalf("strikes=%d: got %v, want %v", tc.strikes, got, tc.want)
		}
	}
}
