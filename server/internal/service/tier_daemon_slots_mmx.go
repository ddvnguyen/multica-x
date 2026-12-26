package service

// M-1190: a daemon executes only so many runs at once
// (MULTICA_DAEMON_MAX_CONCURRENT_TASKS), and that number is shared by every
// runtime and workspace it serves. Tier provider_slots cannot express it: two
// tiers on one host, plus untiered agents on the same host, add up to more runs
// than the daemon starts, and the surplus waits in the queue while tiers on
// other hosts sit idle. The daemon reports the number at registration, so auto
// routing can prefer a tier whose daemon can start the run now. No setting is
// involved.
//
// This is a preference, not a cap. When every candidate is on a full daemon the
// ordinary capacity rules decide, so no task parks or fails because of it. A
// warm session and an explicit pick keep their tier either way.

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// DaemonSlotsMetadataKey is the agent_runtime.metadata key holding the
// daemon's execution slot count, written at registration.
const DaemonSlotsMetadataKey = "daemon_max_concurrent_tasks"

// daemonSlots reads the advertised slot count. 0 means the daemon did not
// report one (an older CLI), which leaves it unbounded here.
func daemonSlots(metadata []byte) int64 {
	if len(metadata) == 0 {
		return 0
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &m); err != nil {
		return 0
	}
	var n int64
	if err := json.Unmarshal(m[DaemonSlotsMetadataKey], &n); err != nil || n < 0 {
		return 0
	}
	return n
}

// daemonFull reports whether the daemon behind rt is already running, or has
// queued, as many runs as it executes at once. excludeID drops one queued row,
// for the stale-stamp sweep. A lookup error reads as not full, so routing falls
// back to the tier's own capacity.
func (s *TaskService) daemonFull(ctx context.Context, rt db.AgentRuntime, excludeID pgtype.UUID) bool {
	slots := daemonSlots(rt.Metadata)
	if slots == 0 || !rt.OwnerID.Valid || !rt.DaemonID.Valid {
		return false
	}
	if !featureflags.MmxSharedConfigEnabled(ctx, s.FeatureFlags) {
		return false
	}
	committed, err := s.Queries.CountMMXCommittedTasksByDaemon(ctx, db.CountMMXCommittedTasksByDaemonParams{
		OwnerID:   rt.OwnerID,
		DaemonID:  rt.DaemonID,
		ExcludeID: excludeID,
	})
	if err != nil {
		slog.Warn("daemon slot count failed", "runtime_id", util.UUIDToString(rt.ID), "error", err)
		return false
	}
	return committed >= slots
}

// runtimesWithFreeDaemonSlot returns runtimes without those on a full daemon,
// and whether any was dropped.
func (s *TaskService) runtimesWithFreeDaemonSlot(ctx context.Context, runtimes map[string]db.AgentRuntime) (map[string]db.AgentRuntime, bool) {
	open := make(map[string]db.AgentRuntime, len(runtimes))
	dropped := false
	for id, rt := range runtimes {
		if s.daemonFull(ctx, rt, pgtype.UUID{}) {
			dropped = true
			continue
		}
		open[id] = rt
	}
	return open, dropped
}

// runtimeDaemonFull is daemonFull for a runtime known only by id.
func (s *TaskService) runtimeDaemonFull(ctx context.Context, runtimeID pgtype.UUID) bool {
	rt, err := s.Queries.GetAgentRuntime(ctx, runtimeID)
	return err == nil && s.daemonFull(ctx, rt, pgtype.UUID{})
}

// preferFreeDaemon runs the auto ladder over runtimes whose daemon can start a
// run now, and over all of runtimes only when that yields nothing. openOnly
// tells pick which of the two passes it is in.
func (s *TaskService) preferFreeDaemon(
	ctx context.Context,
	runtimes map[string]db.AgentRuntime,
	pick func(pool map[string]db.AgentRuntime, openOnly bool) (tierResolution, bool),
) (tierResolution, bool) {
	if open, dropped := s.runtimesWithFreeDaemonSlot(ctx, runtimes); dropped {
		if res, ok := pick(open, true); ok {
			return res, true
		}
	}
	return pick(runtimes, false)
}
