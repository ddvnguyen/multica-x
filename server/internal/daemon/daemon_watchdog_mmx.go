package daemon

// Watchdog, telemetry, and dsh-sink transcript helpers (fork-owned),
// extracted verbatim from daemon.go into this MMX seam file so upstream
// daemon.go keeps only minimal hook calls.

import (
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/redact"
)

// firstOutputWatchdogReason is the M-769 counterpart for a run that never
// produced anything at all. Kept distinct from idleWatchdogReason because the
// two answer different questions for whoever reads the failed run: "it went
// silent mid-work" versus "it never started". The failure_reason stays
// idle_watchdog in both cases so retry policy does not change with wording.
func firstOutputWatchdogReason(window time.Duration) string {
	return fmt.Sprintf("agent produced no first message and no tool call within %s; force-stopped by first-output watchdog", window)
}

// resolveFirstOutputWatchdogBudgetsMMX computes the first-output silence budget
// and silentRunBound passed on agent.ExecOptions before Execute. A run that has
// not produced its first message or tool call yet gets the shorter first-output
// budget instead of the full idle window; M-1089 2a lets a per-tier selection
// budget override the global default while global zero (disabled) still wins.
func resolveFirstOutputWatchdogBudgetsMMX(idleWindow, cfgFirstOutput, tierFirstOutput time.Duration) (firstOutputBudget, silentRunBound time.Duration) {
	firstOutputBudget = cfgFirstOutput
	if tierFirstOutput > 0 {
		if idleWindow > 0 {
			firstOutputBudget = tierFirstOutput
		} else {
			firstOutputBudget = 0
		}
	}
	if firstOutputBudget > 0 && (idleWindow <= 0 || firstOutputBudget >= idleWindow) {
		firstOutputBudget = 0
	}
	silentRunBound = firstOutputBudget
	if silentRunBound == 0 {
		silentRunBound = idleWindow
	}
	return firstOutputBudget, silentRunBound
}

// watchdogReasonMMX names the silence budget that actually tripped the
// watchdog across all three terminal branches in executeAndDrain.
func watchdogReasonMMX(idleWatchdogThreshold *atomic.Int64, firstOutputFired *atomic.Bool) string {
	firedWindow := time.Duration(idleWatchdogThreshold.Load())
	if firstOutputFired.Load() {
		return firstOutputWatchdogReason(firedWindow)
	}
	return idleWatchdogReason(firedWindow)
}

// logWatchdogFiredMMX emits the structured warning and marks first-output firing
// when applicable inside runIdleWatchdogWithClock.
func logWatchdogFiredMMX(taskLog *slog.Logger, firstOutputTripped, toolInFlight bool, idleFor, threshold time.Duration, firedFirstOutput *atomic.Bool) {
	if firstOutputTripped {
		taskLog.Warn("first-output watchdog firing: no message and no tool call, force-stopping run",
			"idle_for", idleFor.Round(time.Second).String(),
			"threshold", threshold.String(),
		)
		firedFirstOutput.Store(true)
		return
	}
	taskLog.Warn("idle watchdog firing: no agent activity, force-stopping run",
		"idle_for", idleFor.Round(time.Second).String(),
		"threshold", threshold.String(),
		"tool_in_flight", toolInFlight,
	)
}

// filterDshSinkBatchMMX implements the M-102 split: under MESSAGE_SINK=dsh the
// transcript is owned by the dsh session store, so only `question` rows are
// reported to the server while seq numbers stay unchanged.
func filterDshSinkBatchMMX(toSend []TaskMessageData, dshSink bool) []TaskMessageData {
	if !dshSink {
		return toSend
	}
	kept := toSend[:0]
	for _, m := range toSend {
		if m.Type == "question" {
			kept = append(kept, m)
		}
	}
	return kept
}

// originalOutputBytesMMX captures the original sanitized byte length of a
// truncated tool_result output for telemetry before truncation drops it.
func originalOutputBytesMMX(raw string, truncated bool) *int32 {
	if !truncated {
		return nil
	}
	originalBytes := int32(len(util.SanitizeTextForPostgres(raw)))
	return &originalBytes
}

// effectiveOutputBytesMMX computes the output-evidence byte count reported on
// idle_watchdog (M-887) and blocked (M-1100) task results. When the backend's
// final Output is empty but the drain observer saw streamed output, a size of 1
// prevents treating the run as zero-output.
func effectiveOutputBytesMMX(output string, sawOutput bool) int64 {
	n := int64(len(output))
	if n == 0 && sawOutput {
		return 1
	}
	return n
}

// questionTaskMessageMMX converts an agent.MessageQuestion event into the
// additive durable `question` transcript row (M-109).
func questionTaskMessageMMX(msgSeq *atomic.Int32, msg agent.Message, observedAt time.Time, taskLog *slog.Logger) TaskMessageData {
	taskLog.Info("agent question parked", "call_id", msg.CallID)
	s := msgSeq.Add(1)
	return TaskMessageData{
		Seq:       int(s),
		Type:      "question",
		Content:   msg.Content,
		Input:     redact.InputMap(msg.Input),
		CreatedAt: observedAt,
	}
}

// tierFirstOutputTimeoutMMX returns the per-tier selection budget (M-919) for
// an auto-tier claim, or zero when unset.
func tierFirstOutputTimeoutMMX(sec int) time.Duration {
	if sec > 0 {
		return time.Duration(sec) * time.Second
	}
	return 0
}
