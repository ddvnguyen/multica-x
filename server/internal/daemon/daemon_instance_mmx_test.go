package daemon

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// M-916 point 1: a predecessor instance is reported alive only after its
// health endpoint answers live. An id alone (stale env, or our own dead
// previous process's drain file) must never spare tasks.
func TestCapturePeerInstanceMMXProbesLiveness(t *testing.T) {
	defer setClaimInstanceStampMMX("", nil)

	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"status":"running"}`)
	}))
	defer live.Close()
	liveAddr := strings.TrimPrefix(live.URL, "http://")

	mkDaemon := func(peerID, peerAddr string) *Daemon {
		cfg := Config{
			ServerBaseURL:      "http://127.0.0.1:1",
			PeerInstanceID:     peerID,
			PeerAddr:           peerAddr,
			WorkspacesRoot:     t.TempDir(),
			Agents:             map[string]AgentEntry{},
			MaxConcurrentTasks: 1,
		}
		return New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}

	// Live predecessor: probed, reported alive.
	d := mkDaemon("peer-inst", liveAddr)
	d.capturePeerInstanceMMX()
	if got := d.alivePeerInstanceIDsMMX(); len(got) != 1 || got[0] != "peer-inst" {
		t.Fatalf("live predecessor: alive = %v, want [peer-inst]", got)
	}

	// Dead predecessor (addr refused): never reported alive, even though
	// the env still carries its id.
	d = mkDaemon("peer-inst", "127.0.0.1:1")
	d.capturePeerInstanceMMX()
	if got := d.alivePeerInstanceIDsMMX(); len(got) != 0 {
		t.Fatalf("dead predecessor: alive = %v, want none", got)
	}

	// Stale id with no address (successor restarted long after): not alive.
	d = mkDaemon("peer-inst", "")
	d.capturePeerInstanceMMX()
	if got := d.alivePeerInstanceIDsMMX(); len(got) != 0 {
		t.Fatalf("addr-less predecessor: alive = %v, want none", got)
	}

	if probePeerAliveMMX(liveAddr) != true {
		t.Fatal("probePeerAliveMMX(live) = false, want true")
	}
	if probePeerAliveMMX("127.0.0.1:1") != false {
		t.Fatal("probePeerAliveMMX(dead) = true, want false")
	}
}

func TestClaimStampPublishing(t *testing.T) {
	defer setClaimInstanceStampMMX("", nil)
	setClaimInstanceStampMMX("inst-1", []string{"peer-1"})
	body := stampClaimBodyMMX(map[string]any{"daemon_id": "d1"})
	if body["instance_id"] != "inst-1" {
		t.Fatalf("instance_id = %v, want inst-1", body["instance_id"])
	}
	alive, _ := body["alive_instance_ids"].([]string)
	if len(alive) != 1 || alive[0] != "peer-1" {
		t.Fatalf("alive_instance_ids = %v, want [peer-1]", body["alive_instance_ids"])
	}
}
