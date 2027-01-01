package daemon

// M-916 S5 (fork-owned): per-process daemon instance identity for
// generational blue-green rollouts. Upstream daemon.go carries only the
// one-line hooks that call into this file.

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// initInstanceMMX mints this process's ephemeral instance id, stamps it on
// the client (singular claims) and publishes it as the process claim stamp
// (batch claims, incl. the WS path whose body is built in wsrpc.go).
func (d *Daemon) initInstanceMMX() {
	d.instanceID = uuid.NewString()
	d.client.SetInstanceID(d.instanceID)
	setClaimInstanceStampMMX(d.instanceID, nil)
	// M-1190: registration reports how many runs this daemon executes at once.
	registerSlotsMMX.Store(int64(d.cfg.MaxConcurrentTasks))
	// M-1257: publish the daemon identity as OTel resource attributes before
	// any task span is created (the provider is built lazily on first span).
	setMmxDaemonIdentityMMX(d.cfg.Generation, d.instanceID, d.cfg.CLIVersion)
}

// capturePeerInstanceMMX reports the predecessor generation as alive only
// after probing its health endpoint live. The rollout hands over the
// predecessor's instance id + address
// (MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID / _ADDR); probing at startup is
// what keeps a stale id (predecessor long dead, or this successor itself
// restarting) from sparing dead tasks forever — the failure mode of
// trusting the id alone.
func (d *Daemon) capturePeerInstanceMMX() {
	peer, addr := d.cfg.PeerInstanceID, strings.TrimSpace(d.cfg.PeerAddr)
	if peer == "" || addr == "" || peer == d.instanceID {
		return
	}
	if !probePeerAliveMMX(addr) {
		d.logger.Info("predecessor instance not reachable; not reporting it alive", "peer_instance_id", peer, "peer_addr", addr)
		return
	}
	d.peerInstanceID = peer
	d.logger.Info("live predecessor daemon generation detected", "instance_id", d.instanceID, "peer_instance_id", peer)
	d.client.SetAliveInstanceIDs([]string{peer})
	setClaimInstanceStampMMX(d.instanceID, []string{peer})
}

// probePeerAliveMMX reports whether a daemon health endpoint answers 200.
func probePeerAliveMMX(addr string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// alivePeerInstanceIDsMMX returns the probed-live predecessor to report to
// recover-orphans, or nil when none was detected.
func (d *Daemon) alivePeerInstanceIDsMMX() []string {
	if d.peerInstanceID == "" || d.peerInstanceID == d.instanceID {
		return nil
	}
	return []string{d.peerInstanceID}
}

// shouldSkipDeregisterMMX reports whether a completed /drain/retire owns
// this exit: the successor generation shares these runtime ids and must
// find them online.
func (d *Daemon) shouldSkipDeregisterMMX() bool {
	if !d.skipDeregister.Load() {
		return false
	}
	d.logger.Info("retire complete: skipping deregister so the successor generation keeps these runtimes online")
	return true
}

// retireStopHeartbeatsMMX reports whether a retire has begun; a retiring
// generation stops overwriting heartbeats its successor now owns.
func (d *Daemon) retireStopHeartbeatsMMX() bool {
	return d.retireStopHeartbeats.Load()
}
