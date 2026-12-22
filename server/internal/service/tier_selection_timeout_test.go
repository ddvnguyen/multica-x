package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestTierFirstOutputTimeoutSec(t *testing.T) {
	t.Setenv(tierCloudSelectTimeoutEnv, "")
	t.Setenv(tierLocalSelectTimeoutEnv, "")
	cases := []struct {
		name         string
		tier         db.ModelTier
		explicit     bool
		isWarmResume bool
		want         int
	}{
		{name: "cloud auto tier", tier: db.ModelTier{QuotaKinds: []string{"cloud"}}, want: 30},
		{name: "unrated quota kinds default to cloud", tier: db.ModelTier{}, want: 30},
		{name: "local auto tier", tier: db.ModelTier{QuotaKinds: []string{"weekly", "local"}}, want: 240},
		{name: "local is case-insensitive", tier: db.ModelTier{QuotaKinds: []string{"LOCAL"}}, want: 240},
		{name: "local_power cost model", tier: db.ModelTier{CostModel: CostModelLocalPower}, want: 240},
		{name: "hour_quota cost model", tier: db.ModelTier{CostModel: CostModelHourQuota}, want: 90},
		{name: "warm cloud auto tier", tier: db.ModelTier{QuotaKinds: []string{"cloud"}}, isWarmResume: true, want: 90},
		{name: "per-tier override wins on explicit pick", tier: db.ModelTier{QuotaKinds: []string{"cloud"}, FirstOutputTimeoutSec: pgtype.Int4{Int32: 180, Valid: true}}, explicit: true, want: 180},
		{name: "explicit pick keeps the global watchdog", tier: db.ModelTier{QuotaKinds: []string{"local"}}, explicit: true, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TierFirstOutputTimeoutSec(tc.tier, tc.explicit, tc.isWarmResume); got != tc.want {
				t.Fatalf("TierFirstOutputTimeoutSec = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestTierFirstOutputTimeoutEnvOverride(t *testing.T) {
	t.Setenv(tierCloudSelectTimeoutEnv, "45s")
	t.Setenv(tierLocalSelectTimeoutEnv, "90s")
	if got := TierFirstOutputTimeoutSec(db.ModelTier{}, false, false); got != 45 {
		t.Fatalf("cloud override = %d, want 45", got)
	}
	if got := TierFirstOutputTimeoutSec(db.ModelTier{QuotaKinds: []string{"local"}}, false, false); got != 90 {
		t.Fatalf("local override = %d, want 90", got)
	}
	// A malformed override must not disable the budget.
	t.Setenv(tierCloudSelectTimeoutEnv, "soon")
	if got := TierFirstOutputTimeoutSec(db.ModelTier{}, false, false); got != 30 {
		t.Fatalf("malformed override = %d, want the 30s default", got)
	}
}

func TestTierFailoverMaxAttempts(t *testing.T) {
	t.Setenv(tierFailoverMaxAttemptsEnv, "")
	if got := tierFailoverMaxAttempts(); got != DefaultTierFailoverMaxAttempts {
		t.Fatalf("default max attempts = %d, want %d", got, DefaultTierFailoverMaxAttempts)
	}
	t.Setenv(tierFailoverMaxAttemptsEnv, "3")
	if got := tierFailoverMaxAttempts(); got != 3 {
		t.Fatalf("override = %d, want 3", got)
	}
	t.Setenv(tierFailoverMaxAttemptsEnv, "0")
	if got := tierFailoverMaxAttempts(); got != DefaultTierFailoverMaxAttempts {
		t.Fatalf("zero override = %d, want the default", got)
	}
}

func TestFailoverChainFromContext(t *testing.T) {
	raw := []byte(`{"failover_root_task_id":"root","failover_attempt":3,"failover_history":[{"task_id":"a","tier_name":"A","reason":"quota","attempt":1}]}`)
	chain := failoverChainFromContext(raw)
	if chain.RootTaskID != "root" || chain.Attempt != 3 || len(chain.History) != 1 {
		t.Fatalf("chain = %+v", chain)
	}
	if chain.History[0].TierName != "A" || chain.History[0].Attempt != 1 {
		t.Fatalf("history hop = %+v", chain.History[0])
	}
	if got := failoverChainFromContext(nil); got.Attempt != 0 || got.RootTaskID != "" {
		t.Fatalf("empty context = %+v, want zero value", got)
	}
}

func TestWithFailoverSuperseded(t *testing.T) {
	raw := []byte(`{"wakeup_id":"w"}`)
	out := withFailoverSuperseded(raw, "replacement")
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded["failover_superseded_by_task_id"] != "replacement" {
		t.Fatalf("superseded id = %v", decoded["failover_superseded_by_task_id"])
	}
	if decoded["wakeup_id"] != "w" {
		t.Fatalf("merge dropped the existing context: %v", decoded)
	}
	if got := failoverSupersededByID(out); got != "replacement" {
		t.Fatalf("failoverSupersededByID = %q", got)
	}
	if got := withFailoverSuperseded(raw, ""); string(got) != string(raw) {
		t.Fatalf("empty replacement must leave the context untouched")
	}
}

func TestTierQuotaKindLocal(t *testing.T) {
	if !tierQuotaKindLocal([]string{"local"}) || tierQuotaKindLocal([]string{"cloud", "weekly"}) {
		t.Fatal("local quota kind detection is wrong")
	}
}

var _ = time.Second
