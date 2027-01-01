package daemon

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
)

// claimPauseOwner records which subsystem currently holds the shared claim
// barrier (pauseClaims). Auto-update and the deploy drain lease both need to
// stop new claims, but each is only allowed to clear its own hold.
type claimPauseOwner uint8

const (
	claimPauseNone claimPauseOwner = iota
	claimPauseUpdate
	claimPauseDrain
)

const (
	drainStateDraining = "draining"
	drainStateDrained  = "drained"
	drainStateAborted  = "aborted"
	drainStateExpired  = "expired"

	drainControlFileName = "daemon-drain.json"
	drainTokenBytes      = 24
	drainLeaseTick       = 10 * time.Millisecond
)

var (
	errDrainBusy          = errors.New("claim barrier already held (another drain or an update)")
	errDrainNotFound      = errors.New("no drain lease")
	errDrainTokenMismatch = errors.New("drain lease token mismatch")
	errDrainRetire        = errors.New("retire is permanent and cannot be aborted")
)

// drainLeaseState is the live lease, guarded by Daemon.claimMu.
type drainLeaseState struct {
	token         string
	state         string
	expiresAt     time.Time
	actor         string
	workflowRunID string
	unit          string
	force         bool
	// retire marks a permanent M-916 S5a retire lease: no expiry, no abort;
	// when drained it stops heartbeats, skips deregister and exits 0.
	retire  bool
	timeout time.Duration
	stop    chan struct{}
}

// drainLeaseView is both the JSON response and the state a caller can act on.
type drainLeaseView struct {
	Status          string `json:"status"`
	Token           string `json:"token,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	ActiveTaskCount int64  `json:"active_task_count"`
	ClaimsInFlight  int    `json:"claims_in_flight"`
	Actor           string `json:"actor,omitempty"`
	WorkflowRunID   string `json:"workflow_run_id,omitempty"`
	Unit            string `json:"unit,omitempty"`
	Force           bool   `json:"force,omitempty"`
	Retire          bool   `json:"retire,omitempty"`
	TimeoutSeconds  int    `json:"timeout_seconds,omitempty"`
}

// drainControlToken is the process-local credential that authorizes use of
// the drain endpoints. It is published to a 0600 file that only the OS user
// running the daemon can read; the listener itself is bound to 127.0.0.1.
var drainControlToken atomic.Pointer[string]

// publishDrainControl generates a fresh control credential for this process
// and writes it together with the actual health port to a 0600 file. The
// deploy script reads that file instead of guessing the profile-derived port,
// so a port collision or a port-0 test listener cannot make it talk to the
// wrong daemon. A stale file from a previous process is overwritten: the
// daemon that wrote it last is the only one whose token is accepted.
func (d *Daemon) publishDrainControl(port int) error {
	token, err := randomDrainToken()
	if err != nil {
		return err
	}
	path, err := d.drainControlPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create drain control directory: %w", err)
	}
	body, err := json.Marshal(struct {
		Port       int    `json:"port"`
		Token      string `json:"token"`
		InstanceID string `json:"instance_id,omitempty"`
		// M-916 S5b: generational rollout reads these to find the live
		// generation and to pass the predecessor instance id onward.
		Generation string `json:"generation,omitempty"`
		DaemonID   string `json:"daemon_id,omitempty"`
	}{Port: port, Token: token, InstanceID: d.instanceID, Generation: d.cfg.Generation, DaemonID: d.cfg.DaemonID})
	if err != nil {
		return err
	}
	// Write to a sibling temp file and rename so a concurrent reader never
	// sees a half-written credential.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".daemon-drain-*.tmp")
	if err != nil {
		return fmt.Errorf("create drain control temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod drain control file: %w", err)
	}
	if _, err := tmp.Write(append(body, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("write drain control file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close drain control file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install drain control file: %w", err)
	}
	// Publish the credential only after the file is readable, so a caller can
	// never hold a token that the published file does not yet describe.
	controlToken := token
	drainControlToken.Store(&controlToken)
	return nil
}

// drainControlPath resolves the drain control file path (explicit config or
// the profile directory), shared by publish and the startup peer capture.
func (d *Daemon) drainControlPath() (string, error) {
	if d.cfg.DrainControlFile != "" {
		return d.cfg.DrainControlFile, nil
	}
	dir, err := cli.ProfileDir(d.cfg.Profile)
	if err != nil {
		return "", fmt.Errorf("resolve drain control directory: %w", err)
	}
	return filepath.Join(dir, drainControlFileName), nil
}

// readDrainControlInstanceID extracts the instance_id a previous daemon
// generation published in its drain control file. Any failure (missing
// file, pre-S5a daemon without the field, malformed JSON) yields "".
func readDrainControlInstanceID(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var control struct {
		InstanceID string `json:"instance_id"`
	}
	if err := json.Unmarshal(data, &control); err != nil {
		return ""
	}
	return control.InstanceID
}

func randomDrainToken() (string, error) {
	buf := make([]byte, drainTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate drain token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func drainTokenEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// beginDrainLease atomically pauses all claim paths and creates a uniquely
// owned lease. The pause is only taken if the daemon is not already paused by
// another barrier; auto-update's trySetClaimBarrier / tryBeginServerUpdate use
// the same check and therefore defer for the lifetime of the lease.
func (d *Daemon) beginDrainLease(ttl time.Duration, actor, workflowRunID, unit string, force bool) (drainLeaseView, error) {
	if ttl <= 0 {
		return drainLeaseView{}, fmt.Errorf("drain timeout must be positive")
	}
	token, err := randomDrainToken()
	if err != nil {
		return drainLeaseView{}, err
	}
	expiresAt := time.Now().UTC().Add(ttl)

	d.claimMu.Lock()
	if d.pauseClaims || (d.drainLease != nil &&
		(d.drainLease.state == drainStateDraining || d.drainLease.state == drainStateDrained)) {
		d.claimMu.Unlock()
		return drainLeaseView{}, errDrainBusy
	}
	d.pauseClaims = true
	d.claimPauseOwner = claimPauseDrain
	lease := &drainLeaseState{
		token:         token,
		state:         drainStateDraining,
		expiresAt:     expiresAt,
		actor:         actor,
		workflowRunID: workflowRunID,
		unit:          unit,
		force:         force,
		timeout:       ttl,
		stop:          make(chan struct{}),
	}
	d.drainLease = lease
	view := drainLeaseViewFrom(lease, d.claimsInFlight, d.activeTasks.Load())
	d.claimMu.Unlock()

	d.logger.Info("drain lease acquired",
		"operation", "drain_begin",
		"actor", actor,
		"workflow_run_id", workflowRunID,
		"unit", unit,
		"force", force,
		"timeout_seconds", int(ttl/time.Second),
		"outcome", drainStateDraining,
		"expires_at_utc", expiresAt.Format(time.RFC3339),
	)
	go d.watchDrainLease(token, lease.stop)
	return view, nil
}

// beginDrainRetire starts a permanent retire (M-916 S5a): the claim barrier
// is taken with no expiry and cannot be aborted. HTTP heartbeats stop
// immediately so this generation stops overwriting last_seen_at; when
// claims, active tasks and the terminal report store are all drained, the
// watcher marks the lease drained, sets skipDeregister and cancels the root
// context so the process exits 0 (successor-generation rearm happens when
// the successor registers and rearms its own dsh summary clocks at startup).
func (d *Daemon) beginDrainRetire(actor, workflowRunID, unit string) (drainLeaseView, error) {
	token, err := randomDrainToken()
	if err != nil {
		return drainLeaseView{}, err
	}

	d.claimMu.Lock()
	if d.pauseClaims || (d.drainLease != nil &&
		(d.drainLease.state == drainStateDraining || d.drainLease.state == drainStateDrained)) {
		d.claimMu.Unlock()
		return drainLeaseView{}, errDrainBusy
	}
	d.pauseClaims = true
	d.claimPauseOwner = claimPauseDrain
	lease := &drainLeaseState{
		token:         token,
		state:         drainStateDraining,
		actor:         actor,
		workflowRunID: workflowRunID,
		unit:          unit,
		force:         true,
		retire:        true,
		stop:          make(chan struct{}),
	}
	d.drainLease = lease
	d.retireStopHeartbeats.Store(true)
	view := drainLeaseViewFrom(lease, d.claimsInFlight, d.activeTasks.Load())
	d.claimMu.Unlock()

	// M-1310: evict idle warm-pool sessions immediately so the retiring
	// generation releases their RAM while its successor warms its own pool.
	// Active in-flight tasks own their process outside the pool (Park returns
	// false once the pool is closed), and Close runs in a goroutine after the
	// claim lock is released so slow child shutdown cannot stall the retire
	// HTTP 200.
	if d.warmPool != nil {
		pool := d.warmPool
		go func() {
			if !pool.Close() {
				d.cleanupUnconfirmed.Store(true)
			}
		}()
	}

	d.logger.Info("drain retire acquired; permanent claim barrier, heartbeats stopped",
		"operation", "drain_retire_begin",
		"actor", actor,
		"workflow_run_id", workflowRunID,
		"unit", unit,
		"outcome", drainStateDraining,
	)
	go d.watchDrainLease(token, lease.stop)
	return view, nil
}

// terminalReportsDrained reports whether the terminal report outbox holds
// no pending reports a retiring daemon must flush before exiting.
func (d *Daemon) terminalReportsDrained() bool {
	if d.terminalReports == nil {
		return true
	}
	items, err := d.terminalReports.list()
	if err != nil {
		return false
	}
	return len(items) == 0
}

// watchDrainLease waits for claims and running tasks to reach zero, then
// marks the lease drained while leaving the claim barrier held. A timeout or
// abort releases the barrier so the daemon resumes claiming on its own if the
// deploy script loses control.
func (d *Daemon) watchDrainLease(token string, stop <-chan struct{}) {
	ticker := time.NewTicker(drainLeaseTick)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}

		d.claimMu.Lock()
		lease := d.drainLease
		if lease == nil || lease.token != token ||
			(lease.state != drainStateDraining && lease.state != drainStateDrained) {
			d.claimMu.Unlock()
			return
		}
		if lease.state == drainStateDraining {
			if !lease.retire && lease.expiresAt.Before(time.Now().UTC()) {
				lease.state = drainStateExpired
				d.clearClaimPauseIfOwner(claimPauseDrain)
				d.claimMu.Unlock()
				d.logger.Warn("drain lease expired; claims resumed",
					"operation", "drain_expire",
					"actor", lease.actor,
					"workflow_run_id", lease.workflowRunID,
					"unit", lease.unit,
					"force", lease.force,
					"timeout_seconds", int(lease.timeout/time.Second),
					"outcome", drainStateExpired,
				)
				return
			}
			if d.claimsInFlight == 0 && d.activeTasks.Load() == 0 && (!lease.retire || d.terminalReportsDrained()) {
				lease.state = drainStateDrained
				retire := lease.retire
				actor, workflowRunID := lease.actor, lease.workflowRunID
				d.claimMu.Unlock()
				d.logger.Info("drain lease idle; claims remain paused",
					"operation", "drain_idle",
					"workflow_run_id", workflowRunID,
					"outcome", drainStateDrained,
				)
				if retire {
					// Permanent retire complete: leave runtimes online for
					// the successor generation and exit 0 via the root
					// context (main maps context.Canceled to exit 0).
					d.skipDeregister.Store(true)
					d.logger.Info("drain retire drained; exiting without deregister",
						"operation", "drain_retire_drained",
						"actor", actor,
						"workflow_run_id", workflowRunID,
						"outcome", drainStateDrained,
					)
					if d.cancelFunc != nil {
						d.cancelFunc()
					}
					return
				}
				continue
			}
		}
		d.claimMu.Unlock()
	}
}

func drainLeaseViewFrom(lease *drainLeaseState, claimsInFlight int, activeTasks int64) drainLeaseView {
	expiresAt := ""
	if !lease.expiresAt.IsZero() {
		expiresAt = lease.expiresAt.UTC().Format(time.RFC3339)
	}
	return drainLeaseView{
		Status:          lease.state,
		Token:           lease.token,
		ExpiresAt:       expiresAt,
		ActiveTaskCount: activeTasks,
		ClaimsInFlight:  claimsInFlight,
		Actor:           lease.actor,
		WorkflowRunID:   lease.workflowRunID,
		Unit:            lease.unit,
		Force:           lease.force,
		Retire:          lease.retire,
		TimeoutSeconds:  int(lease.timeout / time.Second),
	}
}

// drainLeaseStatus returns the state of the lease owned by token, including
// terminal states (aborted/expired) so a deploy can tell a lost lease from a
// missing one. Only the holder of the lease token may read it, so a stale
// deploy cannot observe or abort a newer lease.
func (d *Daemon) drainLeaseStatus(token string) (drainLeaseView, error) {
	d.claimMu.Lock()
	defer d.claimMu.Unlock()
	lease := d.drainLease
	if lease == nil {
		return drainLeaseView{}, errDrainNotFound
	}
	if !drainTokenEqual(lease.token, token) {
		return drainLeaseView{}, errDrainTokenMismatch
	}
	return drainLeaseViewFrom(lease, d.claimsInFlight, d.activeTasks.Load()), nil
}

// abortDrainLease releases the claim pause and marks the lease aborted. Used
// when a deploy cannot confirm it still controls the drain (lost token, lost
// health endpoint, timeout without force).
func (d *Daemon) abortDrainLease(token string) (drainLeaseView, error) {
	d.claimMu.Lock()
	lease := d.drainLease
	if lease == nil {
		d.claimMu.Unlock()
		return drainLeaseView{}, errDrainNotFound
	}
	if !drainTokenEqual(lease.token, token) {
		d.claimMu.Unlock()
		return drainLeaseView{}, errDrainTokenMismatch
	}
	// A retire lease is permanent by design: aborting it would resume
	// claims on a generation that is going away. The caller that wants the
	// old behaviour uses /drain/begin + /drain/abort instead.
	if lease.retire {
		view := drainLeaseViewFrom(lease, d.claimsInFlight, d.activeTasks.Load())
		d.claimMu.Unlock()
		return view, errDrainRetire
	}
	// Abort is idempotent for a lease that already expired or was aborted:
	// the deploy only needs the claims to be resumed, which they already are.
	if lease.state == drainStateAborted || lease.state == drainStateExpired {
		view := drainLeaseViewFrom(lease, d.claimsInFlight, d.activeTasks.Load())
		d.claimMu.Unlock()
		return view, nil
	}
	lease.state = drainStateAborted
	d.clearClaimPauseIfOwner(claimPauseDrain)
	close(lease.stop)
	view := drainLeaseViewFrom(lease, d.claimsInFlight, d.activeTasks.Load())
	d.claimMu.Unlock()

	d.logger.Info("drain lease aborted; claims resumed",
		"operation", "drain_abort",
		"actor", lease.actor,
		"workflow_run_id", lease.workflowRunID,
		"unit", lease.unit,
		"force", lease.force,
		"timeout_seconds", int(lease.timeout/time.Second),
		"outcome", drainStateAborted,
	)
	return view, nil
}

// drainBeginRequest is the body of POST /drain/begin.
type drainBeginRequest struct {
	Actor         string `json:"actor"`
	WorkflowRunID string `json:"workflow_run_id"`
	Unit          string `json:"unit"`
	Force         bool   `json:"force"`
	Timeout       int    `json:"timeout_seconds"`
}

// drainAuthorized checks the process-local control credential. The listener
// is loopback-only; this token stops any other local process from pausing
// claims.
func drainAuthorized(r *http.Request) bool {
	const bearer = "Bearer "
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(header, bearer) {
		return false
	}
	provided := strings.TrimSpace(header[len(bearer):])
	expected := drainControlToken.Load()
	if expected == nil {
		return false
	}
	return drainTokenEqual(provided, *expected)
}

// drainHandler serves the local, authenticated drain control endpoints.
func (d *Daemon) drainHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !drainAuthorized(r) {
			http.Error(w, "unauthorized drain control", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/drain/begin":
			var req drainBeginRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
				return
			}
			if req.Timeout <= 0 || req.Timeout > 24*60*60 {
				http.Error(w, "timeout_seconds must be between 1 and 86400", http.StatusBadRequest)
				return
			}
			view, err := d.beginDrainLease(
				time.Duration(req.Timeout)*time.Second,
				req.Actor, req.WorkflowRunID, req.Unit, req.Force,
			)
			if err != nil {
				status := http.StatusInternalServerError
				if errors.Is(err, errDrainBusy) {
					status = http.StatusConflict
				}
				http.Error(w, err.Error(), status)
				return
			}
			json.NewEncoder(w).Encode(view)

		case r.Method == http.MethodPost && r.URL.Path == "/drain/retire":
			// Permanent retire (M-916 S5a). Body is optional (actor /
			// workflow_run_id / unit for audit); timeout is ignored --
			// a retire never expires and cannot be aborted.
			var req drainBeginRequest
			if r.ContentLength != 0 {
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
					return
				}
			}
			view, err := d.beginDrainRetire(req.Actor, req.WorkflowRunID, req.Unit)
			if err != nil {
				status := http.StatusInternalServerError
				if errors.Is(err, errDrainBusy) {
					status = http.StatusConflict
				}
				http.Error(w, err.Error(), status)
				return
			}
			json.NewEncoder(w).Encode(view)

		case r.Method == http.MethodGet && r.URL.Path == "/drain/status",
			r.Method == http.MethodPost && r.URL.Path == "/drain/status":
			token := strings.TrimSpace(r.Header.Get("X-Multica-Drain-Token"))
			if token == "" {
				http.Error(w, "drain token required", http.StatusBadRequest)
				return
			}
			view, err := d.drainLeaseStatus(token)
			if err != nil {
				d.writeDrainLeaseError(w, err)
				return
			}
			json.NewEncoder(w).Encode(view)

		case r.Method == http.MethodPost && r.URL.Path == "/drain/abort":
			token := strings.TrimSpace(r.Header.Get("X-Multica-Drain-Token"))
			if token == "" {
				http.Error(w, "drain token required", http.StatusBadRequest)
				return
			}
			view, err := d.abortDrainLease(token)
			if err != nil {
				d.writeDrainLeaseError(w, err)
				return
			}
			json.NewEncoder(w).Encode(view)

		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}
}

func (d *Daemon) writeDrainLeaseError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errDrainNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, errDrainTokenMismatch):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, errDrainRetire):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
