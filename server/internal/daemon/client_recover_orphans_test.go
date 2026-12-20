package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// M-916 S5a: alive instance ids ride in the recover-orphans body so the
// server spares tasks a still-running predecessor generation owns.
func TestClient_RecoverOrphansWithAlive_SendsAliveInstanceIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/daemon/runtimes/rt-1/recover-orphans" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var body struct {
			AliveInstanceIDs []string `json:"alive_instance_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if len(body.AliveInstanceIDs) != 1 || body.AliveInstanceIDs[0] != "11111111-2222-3333-4444-555555555555" {
			t.Errorf("alive_instance_ids = %v, want the peer instance", body.AliveInstanceIDs)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"orphaned":0,"retried":0}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	if err := c.RecoverOrphansWithAlive(context.Background(), "rt-1", []string{"11111111-2222-3333-4444-555555555555"}); err != nil {
		t.Fatalf("RecoverOrphansWithAlive: %v", err)
	}
}
