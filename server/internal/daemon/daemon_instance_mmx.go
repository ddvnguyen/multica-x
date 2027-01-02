package daemon

// M-916 S5 (fork-owned): per-process daemon instance identity for
// generational blue-green rollouts. Upstream daemon.go carries only the
// one-line hooks that call into this file.

import (
	"net/http"
	"os"
	"strings"
	"sync"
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

// predecessorPeersEnvMMX lists every older live generation to probe, as
// comma-separated "<instance_id>@<addr>" pairs. It complements the singular
// MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID / _ADDR pair, which stays
// backward-compatible as the newest predecessor. Keeping the whole chain
// lets gen N protect live tasks on both N-1 and N-2 during back-to-back
// deploys (M-1310 gap 1).
const predecessorPeersEnvMMX = "MULTICA_DAEMON_PREDECESSOR_PEERS"

// predecessorPeerMMX is one older generation to probe at startup.
type predecessorPeerMMX struct {
	ID   string
	Addr string
}

// predecessorPeersMMX merges MULTICA_DAEMON_PREDECESSOR_PEERS with the
// singular env pair, dropping self/empty entries and duplicates.
func (d *Daemon) predecessorPeersMMX() []predecessorPeerMMX {
	var peers []predecessorPeerMMX
	seen := make(map[string]bool)
	add := func(id, addr string) {
		id = strings.TrimSpace(id)
		addr = strings.TrimSpace(addr)
		if id == "" || addr == "" || id == d.instanceID || seen[id] {
			return
		}
		seen[id] = true
		peers = append(peers, predecessorPeerMMX{ID: id, Addr: addr})
	}
	for _, part := range strings.Split(os.Getenv(predecessorPeersEnvMMX), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, addr, ok := strings.Cut(part, "@")
		if !ok {
			continue
		}
		add(id, addr)
	}
	add(d.cfg.PeerInstanceID, d.cfg.PeerAddr)
	return peers
}

// capturePeerInstanceMMX reports predecessor generations as alive only
// after probing each health endpoint live. The rollout hands over the
// predecessor chain (MULTICA_DAEMON_PREDECESSOR_PEERS plus the singular
// MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID / _ADDR); probing at startup is
// what keeps a stale id (predecessor long dead, or this successor itself
// restarting) from sparing dead tasks forever — the failure mode of
// trusting the id alone.
func (d *Daemon) capturePeerInstanceMMX() {
	peers := d.predecessorPeersMMX()
	var alive []string
	for _, peer := range peers {
		if !probePeerAliveMMX(peer.Addr) {
			d.logger.Info("predecessor instance not reachable; not reporting it alive", "peer_instance_id", peer.ID, "peer_addr", peer.Addr)
			continue
		}
		alive = append(alive, peer.ID)
		d.logger.Info("live predecessor daemon generation detected", "instance_id", d.instanceID, "peer_instance_id", peer.ID, "peer_addr", peer.Addr)
	}
	if len(alive) == 0 {
		return
	}
	d.peerInstanceIDs = alive
	d.client.SetAliveInstanceIDs(alive)
	setClaimInstanceStampMMX(d.instanceID, alive)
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

// alivePeerInstanceIDsMMX returns the probed-live predecessors to report to
// recover-orphans, or nil when none was detected.
func (d *Daemon) alivePeerInstanceIDsMMX() []string {
	out := make([]string, 0, len(d.peerInstanceIDs))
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

// M-1310: track an async warmPool.Close() launched by beginDrainRetire so
// shutdown waits for it rather than returning early once p.closed is true.
var (
	warmPoolCloseMuMMX   sync.Mutex
	warmPoolCloseDoneMMX = map[*Daemon]chan struct{}{}
	warmPoolCloseOKMMX   = map[*Daemon]bool{}
)

func (d *Daemon) beginWarmPoolCloseMMX() {
	if d.warmPool == nil {
		return
	}
	warmPoolCloseMuMMX.Lock()
	if _, started := warmPoolCloseDoneMMX[d]; started {
		warmPoolCloseMuMMX.Unlock()
		return
	}
	done := make(chan struct{})
	warmPoolCloseDoneMMX[d] = done
	warmPoolCloseMuMMX.Unlock()
	pool := d.warmPool
	go func() {
		ok := pool.Close()
		warmPoolCloseMuMMX.Lock()
		warmPoolCloseOKMMX[d] = ok
		warmPoolCloseMuMMX.Unlock()
		if !ok {
			d.cleanupUnconfirmed.Store(true)
		}
		close(done)
	}()
}

func (d *Daemon) closeWarmPoolAndWaitMMX() bool {
	if d.warmPool == nil {
		return true
	}
	warmPoolCloseMuMMX.Lock()
	done, started := warmPoolCloseDoneMMX[d]
	warmPoolCloseMuMMX.Unlock()
	if !started {
		return d.warmPool.Close()
	}
	<-done
	warmPoolCloseMuMMX.Lock()
	ok := warmPoolCloseOKMMX[d]
	delete(warmPoolCloseDoneMMX, d)
	delete(warmPoolCloseOKMMX, d)
	warmPoolCloseMuMMX.Unlock()
	return ok
}

// filterAgentsByProvidersAndExcludesMMX applies MULTICA_DAEMON_PROVIDERS
// (include) first and then MULTICA_DAEMON_EXCLUDE_PROVIDERS (exclude), so
// the ddv-server main generation can keep every provider except dsh without
// enumerating them, including custom profiles discovered later.
func filterAgentsByProvidersAndExcludesMMX(agents map[string]AgentEntry, providers, excludes []string) map[string]AgentEntry {
	out := filterAgentsByProviders(agents, providers)
	if len(excludes) == 0 {
		return out
	}
	drop := make(map[string]bool, len(excludes))
	for _, p := range excludes {
		drop[p] = true
	}
	filtered := make(map[string]AgentEntry, len(out))
	for name, entry := range out {
		if !drop[name] {
			filtered[name] = entry
		}
	}
	return filtered
}
