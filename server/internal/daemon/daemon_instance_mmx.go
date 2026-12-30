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
}

// capturePeerInstanceMMX reports the predecessor generation(s) as alive only
// after probing each health endpoint live. The rollout hands over the
// predecessor's instance id(s) + address(es)
// (MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID / _ADDR); probing at startup is
// what keeps a stale id (predecessor long dead, or this successor itself
// restarting) from sparing dead tasks forever — the failure mode of
// trusting the id alone.
//
// Multiple comma-separated ids/addresses are supported so a successor can
// spare tasks owned by any live older generation, not only the single peer
// it happened to probe. A probe is retried briefly to absorb a predecessor
// that is still becoming ready.
func (d *Daemon) capturePeerInstanceMMX() {
	peers := splitNonEmptyMMX(d.cfg.PeerInstanceID, ",")
	addrs := splitNonEmptyMMX(d.cfg.PeerAddr, ",")

	var alive []string
	for i, peer := range peers {
		if peer == "" || peer == d.instanceID {
			continue
		}
		addr := ""
		switch {
		case len(addrs) == len(peers):
			addr = strings.TrimSpace(addrs[i])
		case len(addrs) == 1:
			addr = strings.TrimSpace(addrs[0])
		case i < len(addrs):
			addr = strings.TrimSpace(addrs[i])
		}
		addr = strings.TrimSpace(addr)
		if addr == "" {
			d.logger.Info("predecessor instance has no address; not reporting it alive", "peer_instance_id", peer)
			continue
		}
		if !probePeerAliveMMX(addr) {
			d.logger.Info("predecessor instance not reachable; not reporting it alive", "peer_instance_id", peer, "peer_addr", addr)
			continue
		}
		alive = append(alive, peer)
		d.logger.Info("live predecessor daemon generation detected", "instance_id", d.instanceID, "peer_instance_id", peer)
	}

	d.peerInstanceIDs = alive
	if len(alive) > 0 {
		d.client.SetAliveInstanceIDs(alive)
	}
	setClaimInstanceStampMMX(d.instanceID, alive)
}

// probePeerAliveMMX reports whether a daemon health endpoint answers 200.
// It retries briefly so a predecessor that is still starting up is not
// mistaken for dead.
func probePeerAliveMMX(addr string) bool {
	for attempt := 0; attempt < 5; attempt++ {
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://" + addr + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return true
			}
		}
		if attempt < 4 {
			time.Sleep(200 * time.Millisecond)
		}
	}
	return false
}

// alivePeerInstanceIDsMMX returns the probed-live predecessors to report to
// recover-orphans, or nil when none was detected.
func (d *Daemon) alivePeerInstanceIDsMMX() []string {
	var out []string
	for _, id := range d.peerInstanceIDs {
		if id == "" || id == d.instanceID {
			continue
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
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

func splitNonEmptyMMX(s, sep string) []string {
	var out []string
	for _, part := range strings.Split(s, sep) {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}