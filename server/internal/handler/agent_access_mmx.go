package handler

import (
	"net/http"

	"github.com/multica-ai/multica/server/internal/middleware"
)

// actingOriginatorFromRequest returns the acting user for an approved mag_ token
// (M-1195), or "" when none.
func actingOriginatorFromRequest(r *http.Request) string {
	return middleware.ActingForUserIDFromContext(r.Context())
}
