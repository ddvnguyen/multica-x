package daemon

// M-916 S5 (fork-owned): client-side instance stamping. The batch-claim
// body is built by claimTasksBody (client.go) for both the HTTP and the
// WS-first paths — the WS path's builder lives in wsrpc.go, which this
// fork keeps byte-identical to upstream, so the stamp rides a
// process-level value published by Daemon.initInstanceMMX (one daemon
// per CLI process) instead of a wsrpc.go hook.

import (
	"context"
	"fmt"
	"sync/atomic"
)

type claimInstanceStampMMX struct {
	instanceID       string
	aliveInstanceIDs []string
}

var claimInstanceStampMMXPtr atomic.Pointer[claimInstanceStampMMX]

func setClaimInstanceStampMMX(instanceID string, alive []string) {
	claimInstanceStampMMXPtr.Store(&claimInstanceStampMMX{instanceID: instanceID, aliveInstanceIDs: alive})
}

// stampClaimBodyMMX adds instance_id (and probed-alive predecessor ids,
// when any) to a batch-claim body built from the process stamp.
func stampClaimBodyMMX(body map[string]any) map[string]any {
	stamp := claimInstanceStampMMXPtr.Load()
	if stamp == nil {
		return body
	}
	applyClaimStampMMX(body, stamp.instanceID, stamp.aliveInstanceIDs)
	return body
}

func applyClaimStampMMX(body map[string]any, instanceID string, alive []string) {
	if instanceID != "" {
		body["instance_id"] = instanceID
	}
	if len(alive) > 0 {
		body["alive_instance_ids"] = alive
	}
}

// registerSlotsMMX is the daemon's execution slot count (M-1190), published by
// Daemon.initInstanceMMX for the same reason as the claim stamp.
var registerSlotsMMX atomic.Int64

// stampRegisterBodyMMX adds the slot count to a registration body, so the
// server can route tier runs away from a full daemon.
func stampRegisterBodyMMX(body map[string]any) map[string]any {
	if n := registerSlotsMMX.Load(); n > 0 {
		body["max_concurrent_tasks"] = n
	}
	return body
}

// SetInstanceID records this process's ephemeral instance id; it must be
// called before registration/claim traffic.
func (c *Client) SetInstanceID(id string) { c.instanceID = id }

// SetAliveInstanceIDs records probed-alive predecessor instance ids to
// report on recover-orphans and batch claims.
func (c *Client) SetAliveInstanceIDs(ids []string) { c.aliveInstanceIDs = ids }

// stampInstanceID adds this client's instance stamp to a claim body map.
func (c *Client) stampInstanceID(body map[string]any) map[string]any {
	applyClaimStampMMX(body, c.instanceID, c.aliveInstanceIDs)
	return body
}

// RecoverOrphansWithAlive is RecoverOrphans plus the M-916 generational
// guard: aliveInstanceIDs names daemon instances probed still running;
// their stamped tasks are spared server-side.
func (c *Client) RecoverOrphansWithAlive(ctx context.Context, runtimeID string, aliveInstanceIDs []string) error {
	body := map[string]any{}
	if len(aliveInstanceIDs) > 0 {
		body["alive_instance_ids"] = aliveInstanceIDs
	}
	return c.postJSON(ctx, fmt.Sprintf("/api/daemon/runtimes/%s/recover-orphans", runtimeID), body, nil)
}
