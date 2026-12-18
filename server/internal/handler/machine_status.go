package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const defaultDiskWarnGB = 10

// defaultDiskUsedWarnPct is the workspace filesystem capacity threshold that
// raises a machine-status alert (M-991). Overridable per workspace with
// machine_disk_used_warn_pct.
const defaultDiskUsedWarnPct = 85.0

// hostTelemetryFlush records the last flush time per runtime for throttling
// persistHostTelemetry writes to >= 60s (or on threshold crossing).
var hostTelemetryFlush sync.Map

// assembleTaskMachineStatus builds the scoped machine_status payload for a claim
// (M-832). Best-effort: any DB failure degrades to nil and never blocks the
// claim.
func (h *Handler) assembleTaskMachineStatus(ctx context.Context, runtime db.AgentRuntime, ws db.Workspace, serverVersion, serverCommit string) *TaskMachineStatusData {
	ms := &TaskMachineStatusData{
		RuntimeID:     uuidToString(runtime.ID),
		Name:          runtime.Name,
		Status:        runtime.Status,
		ServerVersion: serverVersion,
		ServerCommit:  serverCommit,
	}
	if runtime.LastSeenAt.Valid {
		ms.LastSeenAt = runtime.LastSeenAt.Time.UTC().Format(time.RFC3339)
	}

	// Own runtime host telemetry (from persisted heartbeat snapshot).
	if len(runtime.HostTelemetry) > 0 {
		var ht map[string]any
		if err := json.Unmarshal(runtime.HostTelemetry, &ht); err == nil {
			if v, ok := ht["disk_free_gb"].(float64); ok {
				ms.DiskFreeGB = &v
			}
			if v, ok := ht["disk_used_pct"].(float64); ok {
				ms.DiskUsedPct = &v
			}
			if v, ok := ht["disk_mount"].(string); ok {
				ms.DiskMount = v
			}
			if v, ok := ht["load1"].(float64); ok {
				ms.Load1 = &v
			}
			if v, ok := ht["mem_avail_gb"].(float64); ok {
				ms.MemAvailGB = &v
			}
		}
	}

	// Workspace disk threshold (overridable).
	warnGB := defaultDiskWarnGB
	if n, ok := settingNumber(ws.Settings, "machine_disk_warn_gb"); ok && n > 0 {
		warnGB = n
	}
	usedWarnPct := defaultDiskUsedWarnPct
	if n, ok := settingNumber(ws.Settings, "machine_disk_used_warn_pct"); ok && n > 0 && n <= 100 {
		usedWarnPct = float64(n)
	}

	// Issues: disk_low + runtime_offline across workspace runtimes.
	runtimes, err := h.Queries.ListAgentRuntimes(ctx, runtime.WorkspaceID)
	if err != nil {
		slog.Warn("machine_status: list runtimes failed", "error", err)
		runtimes = []db.AgentRuntime{runtime}
	}

	// Runtime id set for workspace scoping of model-tier cooldown issues.
	runtimeIDs := map[string]bool{}
	for _, rt := range runtimes {
		runtimeIDs[uuidToString(rt.ID)] = true
	}

	seenDisk := map[string]bool{}
	seenDiskPct := map[string]bool{}
	offlineCount := 0
	const maxOfflineIssues = 8
	for _, rt := range runtimes {
		// runtime_offline (capped/grouped to avoid fleet dumps).
		if rt.Status != "online" && offlineCount < maxOfflineIssues {
			reason := rt.Status
			if len(rt.Metadata) > 0 {
				var meta map[string]any
				if err := json.Unmarshal(rt.Metadata, &meta); err == nil {
					if v, ok := meta["offline_reason"].(string); ok && v != "" {
						reason = v
					}
				}
			}
			ms.Issues = append(ms.Issues, TaskMachineStatusIssue{
				Kind:      "runtime_offline",
				RuntimeID: uuidToString(rt.ID),
				Reason:    reason,
			})
			offlineCount++
		}
		// parse host telemetry
		var diskFree *float64
		var diskUsedPct *float64
		var diskMount string
		if len(rt.HostTelemetry) > 0 {
			var ht map[string]any
			if err := json.Unmarshal(rt.HostTelemetry, &ht); err == nil {
				if v, ok := ht["disk_free_gb"].(float64); ok {
					diskFree = &v
				}
				if v, ok := ht["disk_used_pct"].(float64); ok {
					diskUsedPct = &v
				}
				if v, ok := ht["disk_mount"].(string); ok {
					diskMount = v
				}
			}
		}
		if rt.Status == "online" && diskFree != nil && *diskFree < float64(warnGB) {
			key := daemonIDToString(rt.DaemonID) + "|" + diskMount
			if !seenDisk[key] {
				seenDisk[key] = true
				v := *diskFree
				ms.Issues = append(ms.Issues, TaskMachineStatusIssue{
					Kind:       "disk_low",
					RuntimeID:  uuidToString(rt.ID),
					DaemonID:   daemonIDToString(rt.DaemonID),
					DiskMount:  diskMount,
					DiskFreeGB: &v,
				})
			}
		}
		// Capacity alert (M-991): df-style used% crossing, independent of free GB
		// so it also catches a filesystem whose size changed under a steady free
		// byte count. Deduped separately from disk_low so both can coexist.
		if rt.Status == "online" && diskUsedPct != nil && *diskUsedPct >= usedWarnPct {
			key := daemonIDToString(rt.DaemonID) + "|" + diskMount
			if !seenDiskPct[key] {
				seenDiskPct[key] = true
				ms.Issues = append(ms.Issues, TaskMachineStatusIssue{
					Kind:      "disk_used_high",
					RuntimeID: uuidToString(rt.ID),
					DaemonID:  daemonIDToString(rt.DaemonID),
					DiskMount: diskMount,
					Reason:    fmt.Sprintf("used>=%.0f%%", usedWarnPct),
				})
			}
		}
	}

	// model_tier_member cooldown issues (quota strikes).
	if members, err := h.Queries.ListCooldownModelTierMembers(ctx); err == nil {
		count := 0
		for _, m := range members {
			if count >= maxOfflineIssues {
				break
			}
			rid := uuidToString(m.RuntimeID)
			if !runtimeIDs[rid] {
				continue
			}
			ms.Issues = append(ms.Issues, TaskMachineStatusIssue{
				Kind:      "model_tier_member",
				RuntimeID: rid,
				Reason:    "quota_cooldown",
			})
			count++
		}
	}

	// If no issues and no host telemetry at all, still return ms (own runtime).
	return ms
}

// persistHostTelemetry persists a host telemetry snapshot into the dedicated
// host_telemetry jsonb column (best-effort), throttled to at most one write per
// 60s per runtime unless a disk-threshold crossing is detected (M-832).
func (h *Handler) persistHostTelemetry(ctx context.Context, runtimeID string, req protocol.DaemonHeartbeatRequestPayload) {
	// Throttle.
	now := time.Now()
	last, _ := hostTelemetryFlush.Load(runtimeID)
	if t, ok := last.(time.Time); ok {
		crossing := (req.DiskFreeGB != nil && *req.DiskFreeGB < defaultDiskWarnGB) ||
			(req.DiskUsedPct != nil && *req.DiskUsedPct >= defaultDiskUsedWarnPct)
		if !crossing && now.Sub(t) < 60*time.Second {
			return
		}
	}

	ht := map[string]any{}
	if req.DiskFreeGB != nil {
		ht["disk_free_gb"] = *req.DiskFreeGB
	}
	if req.DiskUsedPct != nil {
		ht["disk_used_pct"] = *req.DiskUsedPct
	}
	if req.DiskMount != "" {
		ht["disk_mount"] = req.DiskMount
	}
	if req.Load1 != nil {
		ht["load1"] = *req.Load1
	}
	if req.MemAvailGB != nil {
		ht["mem_avail_gb"] = *req.MemAvailGB
	}
	raw, err := json.Marshal(ht)
	if err != nil {
		return
	}
	// parse runtimeID to uuid param
	_, _ = h.Queries.UpdateAgentRuntimeHostTelemetry(ctx, db.UpdateAgentRuntimeHostTelemetryParams{
		ID:            parseUUID(runtimeID),
		HostTelemetry: raw,
	})
	hostTelemetryFlush.Store(runtimeID, now)
}

func daemonIDToString(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return t.String
}
