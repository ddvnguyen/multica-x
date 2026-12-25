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

	mu           sync.Mutex
	nonceHash    string
	graceExpires time.Time
	extensions    int
	expired      bool
	renewed      chan struct{}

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
}

func (l *runLease) clearNotice() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nonceHash = ""
}

func (l *runLease) acceptExtension(nonce, reason string) (bool, int, string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false, 422, "reason is required"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.nonceHash == "" {
		return false, 409, "no active lease notice"
	}
	if time.Now().After(l.graceExpires) {
		l.nonceHash = ""
		l.expired = true
		return false, 410, "lease grace window expired"
	}
	sum := sha256.Sum256([]byte(nonce))
	if hex.EncodeToString(sum[:]) != l.nonceHash {
		return false, 409, "invalid or stale nonce"
	}
	l.nonceHash = ""
	l.extensions++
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
	// Non-steerable runtimes (opencode, codebuddy, Freebuff Native) cannot
	// receive a mid-turn steer notice. Fall back to checkpoint/cancel-only
	// enforcement: stop the run at slice expiry with lease_expired_no_extension.
	// Renewal via a checkpoint turn is not yet wired for these runtimes.
	if session == nil || session.Supplement == nil {
		if grace <= 0 {
			grace = d.cfg.RunLeaseGrace
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(slice):
		}
		lease.markExpired()
		taskLog.Warn("run lease expired without extension (non-steerable runtime)", "task", taskID)
		cancel()
		return
	}
	if grace <= 0 {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(slice):
		}
		nonce := generateRunLeaseNonce()
		notice := fmt.Sprintf("Your %s time slice is up. If you need more time to finish, run `multica task extend --nonce %s --reason \"<progress + next step>\"` within %s to unlock another %s (unlimited extensions). Otherwise finish and wrap up now.", slice, nonce, grace, slice)
		res, err := session.Supplement(ctx, notice, "steer")
		if err != nil || res == nil {
			taskLog.Info("run lease: notice was not delivered; enforcement disabled", "task", taskID, "error", err)
			lease.clearNotice()
			return
		}
		// Grace starts only after confirmed delivery.
		lease.issueNotice(nonce, grace)
		select {
		case <-lease.renewedSignaled():
			lease.clearNotice()
			continue
		case <-time.After(grace):
			lease.markExpired()
			taskLog.Warn("run lease expired without extension", "task", taskID)
			cancel()
			return
		case <-ctx.Done():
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

// stringTrimSpace is a tiny helper to avoid importing strings in this file's
// hot path? Keep using strings; imported below.

