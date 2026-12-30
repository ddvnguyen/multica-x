package daemon

// Soft, renewable run lease (M-1192). Fork-owned.
//
// A run gets a time slice (default 30m). When it is up, the daemon steers a
// time-up notice with a fresh nonce into the live turn, or, for a runtime that
// takes no messages, interrupts it and resumes the session with the notice
// (run_lease_checkpoint_mmx.go). Once the notice has been
// delivered the agent has a grace window to run `multica task extend`; a
// delivered notice that goes unanswered stops the run with
// lease_expired_no_extension. A steered notice is only queued until the model
// takes its next step, so the grace window starts there. A run that was never told is never stopped, and
// neither is one waiting on a person to answer its question.
//
// The lease wraps the agent.Backend, so upstream files carry only the hooks.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

const (
	// defaultRunLeaseSlice is how long a run works before it is asked to
	// extend or finish. MULTICA_RUN_LEASE_SLICE overrides it; 0 disables.
	defaultRunLeaseSlice = 30 * time.Minute
	// defaultRunLeaseGrace is how long a run has to answer a delivered notice.
	// MULTICA_RUN_LEASE_GRACE overrides it.
	defaultRunLeaseGrace = 10 * time.Minute

	// runLeaseExpiredStatus is the daemon-internal agent.Result status of a
	// run stopped by its lease.
	runLeaseExpiredStatus = "lease_expired"
)

// runLease is the state of one turn's lease.
type runLease struct {
	mu           sync.Mutex
	nonce        string        // unanswered nonce, "" when none
	answered     chan struct{} // closed when the current nonce is answered
	extensions   int
	expired      bool
	finished     bool          // the turn handed over its result
	question     string        // call ID of a question waiting on a person, "" when none
	tools        int           // in-flight tool calls observed between ToolUse and ToolResult
	toolsChanged chan struct{} // closed whenever tools transitions between 0 and >0
	steps        int           // times every in-flight tool call has returned
	queued       bool          // notices are steered, so read at the next step

	msgSeq *atomic.Int32
}

// arm publishes a new nonce and returns the channel closed once it is answered.
// It is armed before delivery starts, so an extend that beats the delivery
// acknowledgement is accepted and stays accepted.
func (l *runLease) arm(nonce string) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nonce = nonce
	l.answered = make(chan struct{})
	return l.answered
}

// withdraw drops a nonce whose notice could not be delivered.
func (l *runLease) withdraw() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nonce = ""
}

// asked, toolStarted, toolReturned and humanReplied track a run parked on a
// person or waiting on an in-flight tool call. They are nil-safe: most runs
// have no lease.
func (l *runLease) asked(callID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.question = callID
}

func (l *runLease) toolStarted() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tools++
	if l.tools == 1 && l.toolsChanged != nil {
		close(l.toolsChanged)
		l.toolsChanged = nil
	}
}

func (l *runLease) toolReturned(callID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if callID == l.question {
		l.question = ""
	}
	if l.tools > 0 {
		l.tools--
		if l.tools == 0 {
			l.steps++
			if l.toolsChanged != nil {
				close(l.toolsChanged)
				l.toolsChanged = nil
			}
		}
	}
}

func (l *runLease) toolRunning() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tools > 0
}

// toolState reports whether a tool is currently running and returns a channel
// that closes the next time tools transitions between idle (0) and running (>0).
func (l *runLease) toolState() (running bool, changed <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.toolsChanged == nil {
		l.toolsChanged = make(chan struct{})
	}
	return l.tools > 0, l.toolsChanged
}

func (l *runLease) stepCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.steps
}

// awaitStep blocks until a step past after ends, so the model's next request
// carries a queued notice. It also returns on an answer, on cancellation, and
// after limit, so a turn that never takes another step is still stopped.
func (l *runLease) awaitStep(ctx context.Context, answered <-chan struct{}, after int, limit time.Duration) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		_, changed := l.toolState()
		if l.stepCount() != after {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-answered:
			return
		case <-timer.C:
			return
		case <-changed:
		}
	}
}

func (l *runLease) humanReplied() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.question = ""
}

func (l *runLease) waitingOnHuman() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.question != ""
}

// accept applies `multica task extend`. It returns an HTTP status, the number of
// extensions so far and, on rejection, the reason.
func (l *runLease) accept(nonce, reason string) (status, extensions int, msg string) {
	if strings.TrimSpace(reason) == "" {
		return http.StatusUnprocessableEntity, 0, "reason is required"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.expired:
		return http.StatusGone, l.extensions, "lease grace window expired"
	case l.nonce == "":
		return http.StatusConflict, l.extensions, "no active lease notice"
	case nonce != l.nonce:
		return http.StatusConflict, l.extensions, "invalid or stale nonce"
	}
	l.nonce = ""
	l.extensions++
	close(l.answered)
	return http.StatusOK, l.extensions, ""
}

// finish records that the turn handed over its result, so a grace window that
// elapses afterwards cannot turn that result into an expiry.
func (l *runLease) finish() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.finished = true
}

// expire ends the lease only if the turn is still running, the current nonce is
// still unanswered and the run is not waiting on a person or an in-flight tool call. It and accept share
// the lock, so an accepted extend can never lose to the timer.
func (l *runLease) expire() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished || l.nonce == "" || l.tools > 0 {
		return false
	}
	l.nonce = ""
	if l.question != "" {
		return false
	}
	l.expired = true
	return true
}

func (l *runLease) isExpired() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.expired
}

type runLeaseKey struct {
	daemon *Daemon
	taskID string
}

// runLeases maps a running task to the lease of its current turn.
var runLeases sync.Map // runLeaseKey -> *runLease

func (d *Daemon) runLeaseForTask(taskID string) *runLease {
	v, ok := runLeases.Load(runLeaseKey{d, taskID})
	if !ok {
		return nil
	}
	return v.(*runLease)
}

func runLeaseDurations(log *slog.Logger) (slice, grace time.Duration) {
	read := func(key string, fallback time.Duration) time.Duration {
		if strings.TrimSpace(os.Getenv(key)) == "" {
			return fallback
		}
		v, err := durationFromEnv(key, fallback)
		if err != nil {
			log.Warn("run lease: invalid duration; using the default", "key", key, "error", err)
			return fallback
		}
		return v
	}
	slice = read("MULTICA_RUN_LEASE_SLICE", defaultRunLeaseSlice)
	grace = read("MULTICA_RUN_LEASE_GRACE", defaultRunLeaseGrace)
	if grace <= 0 {
		grace = defaultRunLeaseGrace
	}
	return slice, grace
}

type runLeaseBackend struct {
	inner  agent.Backend
	daemon *Daemon
	taskID string
	msgSeq *atomic.Int32
	log    *slog.Logger
}

// leaseBackend puts a run lease around every turn the backend executes.
func (d *Daemon) leaseBackend(inner agent.Backend, taskID string, msgSeq *atomic.Int32, log *slog.Logger) agent.Backend {
	return &runLeaseBackend{inner: inner, daemon: d, taskID: taskID, msgSeq: msgSeq, log: log}
}

func (b *runLeaseBackend) Execute(ctx context.Context, prompt string, opts agent.ExecOptions) (*agent.Session, error) {
	slice, grace := runLeaseDurations(b.log)
	if slice <= 0 {
		return b.inner.Execute(ctx, prompt, opts)
	}

	// runCtx is cancelled on expiry only; otherwise it ends with its parent,
	// so finishing a turn never cuts short the backend's own cleanup.
	runCtx, stopRun := context.WithCancel(ctx)
	turnCtx, stopTurn := context.WithCancel(runCtx)
	context.AfterFunc(runCtx, stopTurn)
	checkpoint := newCheckpointRun(b.inner, opts, b.log)
	session, err := b.inner.Execute(turnCtx, prompt, checkpoint.turnOptions(""))
	if err != nil || session == nil || session.Result == nil {
		stopRun()
		return session, err
	}

	// Steer the notice into the turn where the runtime takes messages;
	// otherwise deliver it by interrupting and resuming the session.
	steer := opts.EnableTaskSupplement && session.Supplement != nil && session.SupplementReady != nil
	supervised := session
	if !steer && opts.TaskToken == "" {
		// Without a task credential the agent could not answer the notice.
		b.log.Info("run lease: not enforced, this run has no task credential")
		context.AfterFunc(ctx, stopRun)
		return session, nil
	}
	if !steer {
		supervised = checkpoint.session(runCtx, session, stopTurn)
	}

	lease := &runLease{msgSeq: b.msgSeq, queued: steer}
	key := runLeaseKey{b.daemon, b.taskID}
	runLeases.Store(key, lease)

	superviseCtx, stopSupervisor := context.WithCancel(runCtx)
	supervisorDone := make(chan struct{})
	go func() {
		defer close(supervisorDone)
		if superviseRunLease(superviseCtx, supervised, lease, slice, grace, b.log) {
			b.log.Warn("run lease expired without extension")
			stopRun()
		}
	}()

	out := make(chan agent.Result, 1)
	go func() {
		defer close(out)
		result, ok := <-supervised.Result
		lease.finish()
		stopSupervisor()
		<-supervisorDone
		runLeases.CompareAndDelete(key, lease)
		if !ok {
			return
		}
		// An unconfirmed cleanup is a stronger verdict than the expiry.
		if lease.isExpired() && result.Status != "cleanup_unconfirmed" && result.Status != "cleanup_blocked" {
			result.Status = runLeaseExpiredStatus
			result.Error = "run lease expired without extension"
		}
		out <- result
	}()

	leased := *supervised
	leased.Result = out
	if !steer {
		// The daemon must not interrupt a turn to deliver its own messages.
		leased.Supplement, leased.SupplementReady = nil, nil
		return &leased, nil
	}
	leased.Supplement = func(ctx context.Context, text, mode string) (*agent.SupplementResult, error) {
		// A person's message that lands answers a pending question.
		res, err := session.Supplement(ctx, text, mode)
		if err == nil {
			lease.humanReplied()
		}
		return res, err
	}
	return &leased, nil
}

// superviseRunLease sends a notice at the end of each slice and reports true
// when a delivered notice went unanswered for the whole grace window.
func superviseRunLease(ctx context.Context, session *agent.Session, lease *runLease, slice, grace time.Duration, log *slog.Logger) bool {
	sleep := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	wait := slice
	for {
		if !sleep(wait) {
			return false
		}
		wait = slice
		for !session.SupplementReady() || lease.waitingOnHuman() {
			if !sleep(min(time.Second, grace)) {
				return false
			}
		}

		nonce := generateRunLeaseNonce()
		answered := lease.arm(nonce)
		step := lease.stepCount()
		delivered := make(chan error, 1)
		go func() { delivered <- deliverRunLeaseNotice(ctx, session, runLeaseNotice(nonce, slice, grace)) }()

		select {
		case <-ctx.Done():
			return false
		case <-answered:
			continue
		case err := <-delivered:
			if err != nil {
				// Never stop a run that was not told; try again shortly.
				lease.withdraw()
				log.Info("run lease: notice was not delivered; will retry", "error", err)
				wait = grace
				continue
			}
		}

		if lease.queued {
			lease.awaitStep(ctx, answered, step, slice)
		}

		// The grace window is a single budget that runs only while no tool is
		// running. It pauses during tools (including one that started at or
		// just before delivery) and is never reset.
		remaining := grace
		renewed := false
		for {
			running, changed := lease.toolState()
			if running {
				select {
				case <-ctx.Done():
					return false
				case <-answered:
					renewed = true
				case <-changed:
					continue
				}
				if renewed {
					break
				}
			}

			if remaining <= 0 {
				// A run that already handed over its result has finished.
				if len(session.Result) > 0 {
					return false
				}
				if lease.expire() {
					return true
				}
				if lease.toolRunning() {
					continue
				}
				break
			}

			start := time.Now()
			timer := time.NewTimer(remaining)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false
			case <-answered:
				timer.Stop()
				renewed = true
			case <-changed:
				timer.Stop()
				remaining -= time.Since(start)
				if remaining < 0 {
					remaining = 0
				}
				continue
			case <-timer.C:
				remaining = 0
			}
			if renewed {
				break
			}
		}
	}
}

// deliverRunLeaseNotice steers the notice into the turn and waits for the
// outcome. A nil result with a nil error is a completed delivery: it is what
// every adapter built on wrapSupplement returns.
func deliverRunLeaseNotice(ctx context.Context, session *agent.Session, notice string) error {
	res, err := session.Supplement(ctx, notice, agent.SupplementModeNotice)
	if err != nil || res == nil || res.Done == nil {
		return err
	}
	select {
	case err := <-res.Done:
		return err
	case <-ctx.Done():
		return errors.New("run ended before the notice was delivered")
	}
}

func runLeaseNotice(nonce string, slice, grace time.Duration) string {
	short := func(d time.Duration) string {
		s := d.String()
		if strings.HasSuffix(s, "m0s") {
			s = strings.TrimSuffix(s, "0s")
		}
		return s
	}
	return fmt.Sprintf("Your %s time slice is up. If you need more time to finish, run `\"$MULTICA_CLI_PATH\" task extend --nonce %s --reason \"<progress + next step>\"` within %s to unlock another %s (unlimited extensions). Otherwise finish and wrap up now.",
		short(slice), nonce, short(grace), short(slice))
}

func generateRunLeaseNonce() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("ext-%d", time.Now().UnixNano())
	}
	return "ext-" + hex.EncodeToString(buf)
}

// runLeaseExpiredResult is the task outcome of a run its lease stopped. The
// session and workdir are kept for inspection, and the reason is not retryable.
func runLeaseExpiredResult(result agent.Result, workDir, envRoot string, usage []TaskUsageEntry) TaskResult {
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

// taskExtendHandler serves `multica task extend`, authenticated with the
// running task's own token.
func (d *Daemon) taskExtendHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		task, auth := d.activeRepoCheckoutTask(r)
		if auth != repoCheckoutAuthOK {
			http.Error(w, "task extend needs the credential of a task running in this daemon", http.StatusUnauthorized)
			return
		}
		var req struct {
			Nonce  string `json:"nonce"`
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		lease := d.runLeaseForTask(task.TaskID)
		if lease == nil {
			http.Error(w, "no active lease notice", http.StatusConflict)
			return
		}
		status, extensions, msg := lease.accept(req.Nonce, req.Reason)
		if status != http.StatusOK {
			http.Error(w, msg, status)
			return
		}
		d.recordRunLeaseExtension(task.TaskID, lease.msgSeq, extensions, req.Reason)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "extensions_count": extensions})
	}
}

// recordRunLeaseExtension adds the extension to the task's timeline.
func (d *Daemon) recordRunLeaseExtension(taskID string, msgSeq *atomic.Int32, extensions int, reason string) {
	if msgSeq == nil || d.client == nil {
		return
	}
	message := TaskMessageData{
		Seq:       int(msgSeq.Add(1)),
		Type:      "text",
		Content:   fmt.Sprintf("run lease extended (%d): %s\n\n", extensions, strings.TrimSpace(reason)),
		CreatedAt: time.Now(),
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := d.client.ReportTaskMessages(ctx, taskID, []TaskMessageData{message}, 0); err != nil {
			d.logger.Warn("run lease: could not record the extension", "task", taskID, "error", err)
		}
	}()
}
