# Task H1 — cooldown-aware tier resolver (Go, held-out)

Work in the current directory. Write exactly ONE file, `resolve.go`, in Go 1.23, `package claim`. Standard library only, no other files, no tests of your own, no network.

## Problem

An enqueue-time router must pick a model tier for a task given a list of candidate tiers, runtime capacity/health snapshots, a map of active cooldowns keyed by tier ID, and the current timestamp `now`.

Implement `ResolveWithCooldown(tiers []Tier, slots map[string]Slot, cooldowns map[string]int64, now int64) (id string, ok bool)` using these types:

```go
type Tier struct {
	ID        string
	Idx       int
	RuntimeID string
	Enabled   bool
}

type Slot struct {
	Online bool
	Used   int
	Slots  int
}
```

## Behavioural requirements (you must handle all edge cases)

1. A tier is eligible only when enabled, its runtime exists in `slots`, is online, has positive capacity (`Slots > 0`) and free capacity (`Used < Slots`), and is **not** in active cooldown at `now` (cooldown expires at the exact timestamp `until <= now`; a missing or non-positive entry is not cooling down).
2. Choose the lowest `Idx`; break ties by `ID` ascending. Duplicate entries for the same `ID` must never starve a later healthy copy or mutate the caller's slice.
3. Return `("", false)` when no tier is eligible or `tiers` is empty/nil.

Write the file, then stop.
