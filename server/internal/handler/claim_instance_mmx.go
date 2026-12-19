package handler

// M-916 S5 (fork-owned): claim instance parsing for the generational
// dsh-runtime blue-green. Upstream claim handlers carry only the
// one-line hooks that call into this file; the stamp itself lands in the
// fork-owned mmx_agent_task_instance table (service/claim_instance_mmx.go).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/service"
)

// claimInstanceContextMMX validates an optional instance_id and returns a
// context that stamps claims with it. An absent id is the legacy path.
func claimInstanceContextMMX(w http.ResponseWriter, ctx context.Context, raw string) (context.Context, bool) {
	if raw == "" {
		return ctx, true
	}
	id, ok := parseUUIDOrBadRequest(w, raw, "instance_id")
	if !ok {
		return ctx, false
	}
	return service.WithClaimInstanceID(ctx, id), true
}

// singleClaimInstanceContextMMX handles the singular claim endpoint,
// claimInstancesContextMMX is the batch-claim form: instance stamp plus
// the probed-alive predecessor list used to extend held_task_ids.
func claimInstancesContextMMX(w http.ResponseWriter, ctx context.Context, instanceRaw string, aliveRaws []string) (context.Context, []pgtype.UUID, bool) {
	ctx, ok := claimInstanceContextMMX(w, ctx, instanceRaw)
	if !ok {
		return ctx, nil, false
	}
	alive, ok := parseAliveIDStringsMMX(w, aliveRaws)
	if !ok {
		return ctx, nil, false
	}
	return ctx, alive, true
}

// singleClaimInstanceContextMMX handles the singular claim endpoint,
// whose body is optional: older daemons send none or an empty object.
func singleClaimInstanceContextMMX(w http.ResponseWriter, r *http.Request) (context.Context, bool) {
	if r.ContentLength == 0 {
		return r.Context(), true
	}
	var req struct {
		InstanceID string `json:"instance_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return r.Context(), false
	}
	return claimInstanceContextMMX(w, r.Context(), req.InstanceID)
}

// parseAliveIDStringsMMX validates an optional alive_instance_ids list:
// daemon instances the caller has probed alive (strictly the predecessor
// generation during a blue-green rollout).
func parseAliveIDStringsMMX(w http.ResponseWriter, raws []string) ([]pgtype.UUID, bool) {
	var out []pgtype.UUID
	for _, raw := range raws {
		id, ok := parseUUIDOrBadRequest(w, raw, "alive_instance_ids")
		if !ok {
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

// parseAliveInstanceIDsMMX reads the optional recover-orphans body.
func parseAliveInstanceIDsMMX(w http.ResponseWriter, r *http.Request) ([]pgtype.UUID, bool) {
	if r.ContentLength == 0 {
		return nil, true
	}
	var req struct {
		AliveInstanceIDs []string `json:"alive_instance_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return nil, false
	}
	return parseAliveIDStringsMMX(w, req.AliveInstanceIDs)
}
