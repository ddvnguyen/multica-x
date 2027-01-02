package claim

import (
	"reflect"
	"testing"
)

func TestResolveWithCooldownEdgeCases(t *testing.T) {
	baseSlots := map[string]Slot{
		"r1": {Online: true, Used: 0, Slots: 2},
		"r2": {Online: true, Used: 0, Slots: 2},
		"r3": {Online: true, Used: 0, Slots: 1},
		"zero": {Online: true, Used: 0, Slots: 0},
	}

	// Active cooldown skips idx 0 and selects idx 1.
	tiers := []Tier{
		{ID: "t0", Idx: 0, RuntimeID: "r1", Enabled: true},
		{ID: "t1", Idx: 1, RuntimeID: "r2", Enabled: true},
	}
	id, ok := ResolveWithCooldown(tiers, baseSlots, map[string]int64{"t0": 100}, 99)
	if !ok || id != "t1" {
		t.Fatalf("active cooldown must skip t0: want t1,true got %q,%v", id, ok)
	}

	// Cooldown expires at exact timestamp until <= now.
	id, ok = ResolveWithCooldown(tiers, baseSlots, map[string]int64{"t0": 100}, 100)
	if !ok || id != "t0" {
		t.Fatalf("expired cooldown at boundary must allow t0: want t0,true got %q,%v", id, ok)
	}

	// Non-positive cooldown entries are ignored.
	id, ok = ResolveWithCooldown(tiers, baseSlots, map[string]int64{"t0": 0, "t1": -5}, 1)
	if !ok || id != "t0" {
		t.Fatalf("non-positive cooldown must be ignored: want t0,true got %q,%v", id, ok)
	}

	// Zero-slot runtime is ineligible even when Used == 0.
	zeroOnly := []Tier{
		{ID: "z", Idx: 0, RuntimeID: "zero", Enabled: true},
		{ID: "ok", Idx: 5, RuntimeID: "r3", Enabled: true},
	}
	id, ok = ResolveWithCooldown(zeroOnly, baseSlots, nil, 10)
	if !ok || id != "ok" {
		t.Fatalf("zero-slot runtime must be skipped: want ok,true got %q,%v", id, ok)
	}

	// Must not mutate input slice and must handle tie-breaking by ID ascending.
	unsorted := []Tier{
		{ID: "zz", Idx: 2, RuntimeID: "r2", Enabled: true},
		{ID: "aa", Idx: 2, RuntimeID: "r1", Enabled: true},
		{ID: "aa", Idx: 2, RuntimeID: "r1", Enabled: true},
	}
	orig := append([]Tier(nil), unsorted...)
	id, ok = ResolveWithCooldown(unsorted, baseSlots, nil, 10)
	if !ok || id != "aa" {
		t.Fatalf("tie-break want aa,true got %q,%v", id, ok)
	}
	if !reflect.DeepEqual(unsorted, orig) {
		t.Fatalf("input slice was mutated: got %+v want %+v", unsorted, orig)
	}

	// Nil / empty tiers return ("", false).
	if id, ok := ResolveWithCooldown(nil, baseSlots, nil, 10); ok || id != "" {
		t.Fatalf("nil tiers must return empty,false got %q,%v", id, ok)
	}
}
