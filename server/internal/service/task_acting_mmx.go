package service

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
)

// actingActorUserID returns actorUserID, falling back to the acting user recorded
// on the request context by an approved mag_ token (M-1195).
func actingActorUserID(ctx context.Context, actorUserID pgtype.UUID) pgtype.UUID {
	if actorUserID.Valid {
		return actorUserID
	}
	if id := middleware.ActingForUserIDFromContext(ctx); id != "" {
		if u, err := util.ParseUUID(id); err == nil {
			return u
		}
	}
	return actorUserID
}
