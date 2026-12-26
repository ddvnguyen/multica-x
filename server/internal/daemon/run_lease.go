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

type leaseState int

const (
	leaseIdle leaseState = iota
	leasePendingDelivery
	leaseGrace
	leaseExpired
)

// runLease is the daemon-side state for one run's soft 30-minute lease.
type runLease struct {
	taskID string

	mu           sync.Mutex
	state        leaseState
	round        uint64
	nonceHash    string // hash of the currently issued (or in-flight) nonce
	graceExpires time.Time
	extensions   int
	renewed      chan struct{}

	msgSeq *atomic.Int32
}

func newRunLease(taskID string) *runLease {
	return &runLease{taskID: taskID}
}

func hashRunLeaseNonce(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return hex.EncodeToString(sum[:])
}

// beginNotice arms a new lease round before delivering the time-up notice.
// It allocates the round's renewed channel once and allows an early
// `multica task extend` to be accepted before grace starts.
// Returns (0, nil) if the lease has already expired.
func (l *runLease) beginNotice(nonce string) (uint64, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state == leaseExpired {
		return 0, nil
	}
	l.round++
	l.state = leasePendingDelivery
	l.nonceHash = hashRunLeaseNonce(nonce)
	l.graceExpires = time.Time{}
	l.renewed = make(chan struct{}, 1)
	return l.round, l.renewed
}

// startGrace transitions the given round from leasePendingDelivery to
// leaseGrace. If acceptExtension already completed this round before
// SupplementResult.Done resolved, it returns alreadyRenewed=true without
// re-arming nonceHash or replacing renewed.
func (l *runLease) startGrace(round uint64, grace time.Duration) (alreadyRenewed bool, active bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state == leaseExpired || l.round != round {
		return false, false
	}
	if l.state == leaseIdle {
		return true, true
	}
	if l.state != leasePendingDelivery {
		return false, false
	}
	l.state = leaseGrace
	l.graceExpires = time.Now().Add(grace)
	return false, true
}

func (l *runLease) clearNotice(round uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.round != round || l.state == leaseExpired {
		return
	}
	l.state = leaseIdle
	l.nonceHash = ""
	l.graceExpires = time.Time{}
	l.renewed = nil
}

func (l *runLease) acceptExtension(nonce, reason string) (bool, int, string) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false, 422, "reason is required"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state == leaseExpired {
		return false, 410, "lease grace window expired"
	}
	if (l.state != leasePendingDelivery && l.state != leaseGrace) || l.nonceHash == "" {
		return false, 409, "no active lease notice"
	}
	if l.state == leaseGrace && time.Now().After(l.graceExpires) {
		l.state = leaseExpired
		l.nonceHash = ""
		l.graceExpires = time.Time{}
		return false, 410, "lease grace window expired"
	}
	if hashRunLeaseNonce(nonce) != l.nonceHash {
		return false, 409, "invalid or stale nonce"
	}
	l.state = leaseIdle
	l.nonceHash = ""
	l.graceExpires = time.Time{}
	l.extensions++
	if l.renewed != nil {
		select {
		case l.renewed <- struct{}{}:
		default:
		}
	}
	return true, 200, ""
}

func (l *runLease) isExpired() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state == leaseExpired
}

// expireIfUnanswered expires the lease only if the given round is still in
// leaseGrace. Returns true if it expired (caller should cancel), false if an
// extend already landed or the round was superseded.
func (l *runLease) expireIfUnanswered(round uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.round != round || l.state != leaseGrace {
		return false
	}
	l.state = leaseExpired
	l.nonceHash = ""
	l.graceExpires = time.Time{}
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

type daemonRunLeaseRegistry struct {
	mu     sync.RWMutex
	byTok  map[string]*runLease
	byTask map[string]*runLease
}

var daemonRunLeaseRegistries sync.Map // map[*Daemon]*daemonRunLeaseRegistry

func (d *Daemon) leaseRegistry(create bool) *daemonRunLeaseRegistry {
	if v, ok := daemonRunLeaseRegistries.Load(d); ok {
		return v.(*daemonRunLeaseRegistry)
	}
	if !create {
		return nil
	}
	reg := &daemonRunLeaseRegistry{
		byTok:  make(map[string]*runLease),
		byTask: make(map[string]*runLease),
	}
	actual, _ := daemonRunLeaseRegistries.LoadOrStore(d, reg)
	return actual.(*daemonRunLeaseRegistry)
}

func (d *Daemon) registerRunLease(token string, lease *runLease) {
	reg := d.leaseRegistry(true)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.byTok[token] = lease
	reg.byTask[lease.taskID] = lease
}

func (d *Daemon) clearRunLease(token string) {
	reg := d.leaseRegistry(false)
	if reg == nil {
		return
	}
	reg.mu.Lock()
	if lease, ok := reg.byTok[token]; ok {
		delete(reg.byTok, token)
		delete(reg.byTask, lease.taskID)
	}
	empty := len(reg.byTok) == 0 && len(reg.byTask) == 0
	reg.mu.Unlock()
	if empty {
		daemonRunLeaseRegistries.Delete(d)
	}
}

func (d *Daemon) runLeaseForTask(taskID string) *runLease {
	reg := d.leaseRegistry(false)
	if reg == nil {
		return nil
	}
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.byTask[taskID]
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
	reg := d.leaseRegistry(false)
	if reg == nil {
		return nil, repoCheckoutAuthUnknownCredential
	}
	reg.mu.RLock()
	lease, ok := reg.byTok[token]
	reg.mu.RUnlock()
	if !ok {
		return nil, repoCheckoutAuthUnknownCredential
	}
	return lease, repoCheckoutAuthOK
}

func (d *Daemon) runLeaseSupervisor(ctx context.Context, agentCtx context.Context, cancel context.CancelFunc, session *agent.Session, taskID string, lease *runLease, taskLog *slog.Logger) {
	slice, grace := runLeaseDurations()
	d.runLeaseSupervisorWithDurations(agentCtx, cancel, session, taskID, lease, slice, grace, taskLog)
}

func (d *Daemon) runLeaseSupervisorWithDurations(agentCtx context.Context, cancel context.CancelFunc, session *agent.Session, taskID string, lease *runLease, slice, grace time.Duration, taskLog *slog.Logger) {
	if slice <= 0 || grace <= 0 {
		return
	}
	// Only run where notice delivery is really installed.
	if session == nil || session.Supplement == nil || session.SupplementReady == nil {
		return
	}

	for {
		sliceTimer := time.NewTimer(slice)
		select {
		case <-agentCtx.Done():
			sliceTimer.Stop()
			return
		case <-sliceTimer.C:
		}

		// Wait for supplement to target a live turn.
		for !session.SupplementReady() {
			readyTimer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-agentCtx.Done():
				readyTimer.Stop()
				return
			case <-readyTimer.C:
			}
		}

		nonce := generateRunLeaseNonce()
		round, renewed := lease.beginNotice(nonce)
		if round == 0 {
			return
		}
		notice := fmt.Sprintf("Your %s time slice is up. If you need more time to finish, run `multica task extend --nonce %s --reason \"<progress + next step>\"` within %s to unlock another %s (unlimited extensions). Otherwise finish and wrap up now.", slice, nonce, grace, slice)

		res, err := session.Supplement(agentCtx, notice, "steer")
		if err != nil || res == nil {
			lease.clearNotice(round)
			taskLog.Info("run lease: notice was not delivered; will retry on next slice", "task", taskID, "error", err)
			if agentCtx.Err() != nil {
				return
			}
			continue
		}

		// Grace starts only when SupplementResult.Done reports nil.
		if res.Done != nil {
			select {
			case derr := <-res.Done:
				if derr != nil {
					lease.clearNotice(round)
					taskLog.Info("run lease: notice delivery failed; will retry on next slice", "task", taskID, "error", derr)
					if agentCtx.Err() != nil {
						return
					}
					continue
				}
			case <-agentCtx.Done():
				lease.clearNotice(round)
				return
			}
		}

		alreadyRenewed, active := lease.startGrace(round, grace)
		if !active {
			return
		}
		if alreadyRenewed {
			continue
		}

		graceTimer := time.NewTimer(grace)
		select {
		case <-renewed:
			graceTimer.Stop()
			continue
		case <-graceTimer.C:
			if lease.expireIfUnanswered(round) {
				taskLog.Warn("run lease expired without extension", "task", taskID)
				cancel()
				return
			}
			continue
		case <-agentCtx.Done():
			graceTimer.Stop()
			return
		}
	}
}

func generateRunLeaseNonce() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("ext-%d", time.Now().UnixNano())
	}
	return "ext-" + hex.EncodeToString(buf)
}
