package daemon

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// startRunLeaseSupervisor launches the daemon-side run-lease supervisor when a
// lease is registered, task supplement is negotiated, and notice delivery is
// installed. It returns a channel that is closed when the supervisor exits
// (nil when no supervisor was started), so the caller can join it before
// returning. Fork-owned (M-1192): keeps the launch logic out of upstream
// daemon.go for the ratchet check.
func (d *Daemon) startRunLeaseSupervisor(ctx context.Context, agentCtx context.Context, agentCancel context.CancelFunc, opts agent.ExecOptions, session *agent.Session, taskID string, taskLog *slog.Logger) chan struct{} {
	slice, grace := runLeaseDurations()
	if slice <= 0 || grace <= 0 {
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
		d.runLeaseSupervisorWithDurations(agentCtx, agentCancel, session, taskID, lease, slice, grace, taskLog)
	}()
	return done
}

// setRunLeaseMsgSeq attaches the task's transcript sequence counter to the
// active run lease so accepted extensions can emit a timeline message.
// Fork-owned (M-1192).
func (d *Daemon) setRunLeaseMsgSeq(taskID string, seq *atomic.Int32) {
	if lease := d.runLeaseForTask(taskID); lease != nil {
		lease.setMsgSeq(seq)
	}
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

// leaseExpiredTaskResult maps an expired-lease agent.Result to a blocked
// TaskResult carrying ReasonLeaseExpiredNoExtension. Fork-owned (M-1192).
func leaseExpiredTaskResult(result agent.Result, workDir, envRoot string, usage []TaskUsageEntry) TaskResult {
	return TaskResult{
		Status:        "blocked",
		Comment:       result.Error,
		SessionID:     result.SessionID,
		WorkDir:       workDir,
		EnvRoot:       envRoot,
		FailureReason: taskfailure.ReasonLeaseExpiredNoExtension.String(),
		Usage:         usage,
	}
}
