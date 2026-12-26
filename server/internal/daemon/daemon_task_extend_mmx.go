package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// registerTaskExtendRoutes mounts the run-lease extension HTTP endpoints.
// Fork-owned (M-1192): keeps health.go to a single hook line.
func (d *Daemon) registerTaskExtendRoutes(mux *http.ServeMux) {
	h := d.taskExtendHandler()
	mux.HandleFunc("/task/extend", h)
	mux.HandleFunc("/lease/extend", h)
}

// taskExtendHandler handles `multica task extend` / `lease extend` requests.
// Fork-owned (M-1192): moved out of health.go to keep the upstream diff ratchet clean.
func (d *Daemon) taskExtendHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		lease, authResult := d.activeRunLease(r)
		if authResult != repoCheckoutAuthOK {
			http.Error(w, "task extend credential is not bound to a task running in this daemon", http.StatusUnauthorized)
			return
		}
		var req struct {
			Nonce  string `json:"nonce"`
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		ok, status, msg := lease.acceptExtension(req.Nonce, req.Reason)
		if !ok {
			http.Error(w, msg, status)
			return
		}
		if ptr := lease.msgSeqPtr(); ptr != nil {
			go func() {
				seq := int(ptr.Add(1))
				m := TaskMessageData{
					Seq:       seq,
					Type:      "text",
					Content:   "run lease extended: " + strings.TrimSpace(req.Reason) + "\n\n",
					CreatedAt: time.Now(),
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _ = d.client.ReportTaskMessages(ctx, lease.taskID, []TaskMessageData{m}, 0)
			}()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":               true,
			"extensions_count": lease.extensionCount(),
		})
	}
}
