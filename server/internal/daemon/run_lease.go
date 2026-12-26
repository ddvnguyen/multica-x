package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// runLease is the daemon-side state for one run's soft 30-minute lease.
type runLease struct {
	taskID string

	mu            sync.Mutex
	nonceHash     string // hash of the currently issued (or in-flight) nonce
	graceExpires  time.Time
	extensions     int
	expired       bool
	earlyExtended bool // an extend was accepted before grace started
	renewed       chan struct{}

	msgSeq *atomic.Int32
}

func newRunLease(taskID string) *runLease {
	return &runLease{taskID: taskID, renewed: make(chan struct{}, 1)}
}

func (l *runLease) issueNotice(nonce string, grace time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sum := sha256.Sum256([]byte(nonce))
	l.nonceHash = hex.EncodeToString(sum[:])
	l.graceExpires = time.Now().Add(grace)
	l.renewed = make(chan struct{}, 1)
	l.earlyExtended = false
}

// setPendingNonce records a nonce that has been generated for a notice that
// has not yet been delivered (grace not started). It lets an early
// `multica task extend` be accepted before grace starts.
func (l *runLease) setPendingNonce(nonce string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sum := sha256.Sum256([]byte(nonce))
	l.nonceHash = hex.EncodeToString(sum[:])
	if l.renewed == nil {
		l.renewed = make(chan struct{}, 1)
	}
	l.earlyExtended = false
}

func (l *runLease) clearNotice() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nonceHash = ""
	l.graceExpires = time.Time{}
}

func (l *runLease) acceptExtension(nonce, reason string) (bool, int, string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false, 422, "reason is required"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.expired {
		return false, 410, "lease grace window expired"
	}
	if l.nonceHash == "" {
		return false, 409, "no active lease notice"
	}
	// Early extend: grace has not started yet (notice still being delivered).
	// Accept it instead of 409.
	early := l.graceExpires.IsZero()
	if !early && time.Now().After(l.graceExpires) {
		l.nonceHash = ""
		l.expired = true
		return false, 410, "lease grace window expired"
	}
	sum := sha256.Sum256([]byte(nonce))
	if hex.EncodeToString(sum[:]) != l.nonceHash {
		return false, 409, "invalid or stale nonce"
	}
	l.nonceHash = ""
	l.graceExpires = time.Time{}
	l.extensions++
	if early {
		l.earlyExtended = true
	}
	select {
	case l.renewed <- struct{}{}:
	default:
	}
	return true, 200, ""
}

func (l *runLease) isExpired() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.expired
}

func (l *runLease) markExpired() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expired = true
	l.nonceHash = ""
	l.graceExpires = time.Time{}
}

// expireIfUnanswered expires the lease only if the current nonce is still
// unanswered. Returns true if it expired (caller should cancel), false if an
// extend already landed in the meantime.
func (l *runLease) expireIfUnanswered() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.nonceHash == "" {
		return false
	}
	l.expired = true
	l.nonceHash = ""
	l.graceExpires = time.Time{}
	return true
}

// consumeEarlyExtension reports whether an extend was accepted before grace
// started, clearing the flag.
func (l *runLease) consumeEarlyExtension() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.earlyExtended {
		return false
	}
	l.earlyExtended = false
	return true
}

func (l *runLease) setMsgSeq(seq *atomic.Int32) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgSeq = seq
}

func (l *runLease) msgSeqPtr() *atomic.Int32 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.msgSeq
}

func (l *runLease) extensionCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.extensions
}

func (d *Daemon) registerRunLease(token string, lease *runLease) {
	d.runLeaseMu.Lock()
	defer d.runLeaseMu.Unlock()
	if d.runLeaseState == nil {
		d.runLeaseState = make(map[string]*runLease)
	}
	d.runLeaseState[token] = lease
	if d.runLeaseByTask == nil {
		d.runLeaseByTask = make(map[string]*runLease)
	}
	d.runLeaseByTask[lease.taskID] = lease
}

func (d *Daemon) clearRunLease(token string) {
	d.runLeaseMu.Lock()
	defer d.runLeaseMu.Unlock()
	if lease, ok := d.runLeaseState[token]; ok {
		delete(d.runLeaseState, token)
		if d.runLeaseByTask != nil {
			delete(d.runLeaseByTask, lease.taskID)
		}
	}
}

func (d *Daemon) runLeaseForTask(taskID string) *runLease {
	d.runLeaseMu.Lock()
	defer d.runLeaseMu.Unlock()
	if d.runLeaseByTask == nil {
		return nil
	}
	return d.runLeaseByTask[taskID]
}

func (d *Daemon) activeRunLease(r *http.Request) (*runLease, repoCheckoutAuthResult) {
	const bearer = "Bearer "
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(header, bearer) {
		return nil, repoCheckoutAuthNoCredential
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, bearer))
	if token == "" {
		return nil, repoCheckoutAuthNoCredential
	}
	d.runLeaseMu.RLock()
	lease, ok := d.runLeaseState[token]
	d.runLeaseMu.RUnlock()
	if !ok {
		return nil, repoCheckoutAuthUnknownCredential
	}
	return lease, repoCheckoutAuthOK
}

func (d *Daemon) runLeaseSupervisor(ctx context.Context, agentCtx context.Context, cancel context.CancelFunc, session *agent.Session, taskID string, lease *runLease, taskLog *slog.Logger) {
	slice := d.cfg.RunLeaseSlice
	grace := d.cfg.RunLeaseGrace
	if slice <= 0 {
		return
	}
	// Only run where notice delivery is really installed.
	if session == nil || session.Supplement == nil || session.SupplementReady == nil {
		return
	}
	if grace <= 0 {
		grace = d.cfg.RunLeaseGrace
	}
	if grace <= 0 {
		return
	}

	consecutiveFailures := 0
	deliveredAny := false
	for {
		select {
		case <-agentCtx.Done():
			return
		case <-time.After(slice):
		}

		// Wait for supplement to target a live turn.
		for session.SupplementReady != nil && !session.SupplementReady() {
			select {
			case <-agentCtx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}

		nonce := generateRunLeaseNonce()
		lease.setPendingNonce(nonce)
		notice := fmt.Sprintf("Your %s time slice is up. If you need more time to finish, run `multica task extend --nonce %s --reason \"<progress + next step>\"` within %s to unlock another %s (unlimited extensions). Otherwise finish and wrap up now.", slice, nonce, grace, slice)

		res, err := session.Supplement(agentCtx, notice, "steer")
		if err != nil || res == nil {
			consecutiveFailures++
			lease.clearNotice()
			taskLog.Info("run lease: notice was not delivered; will retry", "task", taskID, "error", err, "failures", consecutiveFailures)
			if !deliveredAny {
				taskLog.Info("run lease: notice never delivered; enforcement disabled", "task", taskID)
				return
			}
			if consecutiveFailures >= 2 {
				lease.markExpired()
				taskLog.Warn("run lease expired without extension", "task", taskID)
				cancel()
				return
			}
			continue
		}

		// Grace starts only when SupplementResult.Done reports nil.
		if res.Done != nil {
			select {
			case derr := <-res.Done:
				if derr != nil {
					consecutiveFailures++
					lease.clearNotice()
					taskLog.Info("run lease: notice delivery failed; will retry", "task", taskID, "error", derr, "failures", consecutiveFailures)
					if !deliveredAny {
						taskLog.Info("run lease: notice never delivered; enforcement disabled", "task", taskID)
						return
					}
					if consecutiveFailures >= 2 {
						lease.markExpired()
						taskLog.Warn("run lease expired without extension", "task", taskID)
						cancel()
						return
					}
					continue
				}
			case <-agentCtx.Done():
				return
			}
		}

		consecutiveFailures = 0
		deliveredAny = true
		if lease.consumeEarlyExtension() {
			lease.clearNotice()
			continue
		}
		lease.issueNotice(nonce, grace)

		select {
		case <-lease.renewedSignaled():
			lease.clearNotice()
			continue
		case <-time.After(grace):
			if lease.expireIfUnanswered() {
				taskLog.Warn("run lease expired without extension", "task", taskID)
				cancel()
				return
			}
			lease.clearNotice()
			continue
		case <-agentCtx.Done():
			return
		}
	}
}

func (l *runLease) renewedSignaled() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.renewed == nil {
		l.renewed = make(chan struct{}, 1)
	}
	return l.renewed
}

func generateRunLeaseNonce() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("ext-%d", time.Now().UnixNano())
	}
	return "ext-" + hex.EncodeToString(buf)
}
