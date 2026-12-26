package daemon

import (
	"context"
	"log/slog"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// startRunLeaseSupervisor launches the daemon-side run-lease supervisor when a
// lease is registered and notice delivery is installed. It returns a channel that
// is closed when the supervisor exits (nil when no supervisor was started), so
// the caller can join it before returning. Fork-owned (M-1192): keeps the
// launch logic out of the upstream daemon.go file for the ratchet check.
func (d *Daemon) startRunLeaseSupervisor(ctx context.Context, agentCtx context.Context, agentCancel context.CancelFunc, opts agent.ExecOptions, session *agent.Session, taskID string, taskLog *slog.Logger) chan struct{} {
	if d.cfg.RunLeaseSlice <= 0 {
		return nil
	}
	if !opts.EnableTaskSupplement {
		taskLog.Info("run lease: task supplement not negotiated; enforcement disabled", "task", taskID)
		return nil
	}
	lease := d.runLeaseForTask(taskID)
	if lease == nil {
		taskLog.Info("run lease: no lease registered; enforcement disabled", "task", taskID)
		return nil
	}
	if session == nil || session.Supplement == nil || session.SupplementReady == nil {
		taskLog.Info("run lease: notice delivery not installed; enforcement disabled", "task", taskID)
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.runLeaseSupervisor(ctx, agentCtx, agentCancel, session, taskID, lease, taskLog)
	}()
	return done
}


// applyLeaseExpired rewrites the terminal result when the run's lease expired.
// Fork-owned (M-1192).
func (d *Daemon) applyLeaseExpired(finalResult *agent.Result, finalErr *error, taskID string) {
	if lease := d.runLeaseForTask(taskID); lease != nil && lease.isExpired() {
		finalResult.Status = "lease_expired"
		if finalResult.Error == "" {
			finalResult.Error = "run lease expired without extension"
		}
		*finalErr = nil
	}
}
