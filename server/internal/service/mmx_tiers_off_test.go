package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// M-965 (S3): off-state dispatch for mmx_tiers. When the module is off,
// tier resolution is skipped and dispatch falls back to the agent's own
// runtime/model (upstream shape), with empty tier stamps; a Role/agent
// without a runtime errors cleanly instead of inserting a NULL-runtime row.
func TestMmxTiersOffDispatchesViaRuntimeID(t *testing.T) {
	ctx := context.Background()
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxTiers, featureflag.Rule{Default: false})
	flags := featureflag.NewService(provider)

	tsvc := &TaskService{FeatureFlags: flags}

	// Valid runtime -> upstream dispatch shape, empty tier stamps.
	runtimeID := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	agent := db.Agent{RuntimeID: runtimeID, UseTiers: true}
	res, parked, queuedOnly, err := tsvc.applyTierResolutionWithOverride(ctx, agent, pgtype.UUID{}, nil, TierTriggerOverride{}, pgtype.UUID{})
	if err != nil {
		t.Fatalf("valid runtime: unexpected err %v", err)
	}
	if !res.runtimeID.Valid || res.runtimeID != runtimeID {
		t.Fatalf("valid runtime: runtimeID = %+v, want %+v", res.runtimeID, runtimeID)
	}
	if !res.hasCapacity {
		t.Fatal("valid runtime: hasCapacity = false, want true")
	}
	if parked.Valid {
		t.Fatal("valid runtime: parked = true, want false")
	}
	if queuedOnly {
		t.Fatal("valid runtime: queuedOnly = true, want false")
	}
	if res.tierID.Valid || res.memberID.Valid {
		t.Fatal("valid runtime: tier/member stamp not empty")
	}

	// No runtime -> clean error, no NULL-runtime row.
	agent2 := db.Agent{UseTiers: true}
	_, _, _, err = tsvc.applyTierResolutionWithOverride(ctx, agent2, pgtype.UUID{}, nil, TierTriggerOverride{}, pgtype.UUID{})
	if err == nil {
		t.Fatal("missing runtime: expected error, got nil")
	}
}
