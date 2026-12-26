
package handler

import "net/http"

// actingOriginatorFromRequest returns the acting user for an approved mag_ token
// (M-1195), or "" when none.
func actingOriginatorFromRequest(r *http.Request) string {
	if r.Header.Get("X-Actor-Source") != "agent_token" {
		return ""
	}
	return r.Header.Get("X-MMX-Acting-For-User-ID")
}
