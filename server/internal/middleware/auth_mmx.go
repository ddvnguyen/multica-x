package middleware

import (
	"context"
	"net/http"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// agentTokenActingFor resolves the acting user for an approved mag_ token carrying
// the Owner-request mark, or "" when the mark is not honoured (M-1195).
func agentTokenActingFor(r *http.Request, queries *db.Queries, at db.AgentToken, userID string) string {
	if !at.ActForCreator || r.Header.Get("X-MMX-Owner-Request") != "1" {
		return ""
	}
	member, err := queries.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{
		UserID:      at.UserID,
		WorkspaceID: at.WorkspaceID,
	})
	if err != nil || member.Role != "owner" {
		return ""
	}
	return userID
}


// Acting-for-user context helpers (M-1195). The auth middleware sets these
// when an approved mag_ token carries a valid Owner-request mark.
type actingForUserKey struct{}

func WithActingForUser(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, actingForUserKey{}, userID)
}

func ActingForUserIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(actingForUserKey{}).(string); ok {
		return v
	}
	return ""
}

type actingForTokenIDKey struct{}

func ActingForTokenIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(actingForTokenIDKey{}).(string); ok {
		return v
	}
	return ""
}
