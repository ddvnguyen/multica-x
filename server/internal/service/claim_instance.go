package service

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
)

// claimInstanceIDContextKey carries the claiming daemon's ephemeral
// per-process instance id (M-916 S5a) from the claim handlers into
// claimTaskWithOutcome, which stamps it on the claimed row. Context-carried
// (rather than a new parameter on every Claim* signature) because the claim
// entry points are shared with many existing callers/tests that claim
// without an instance.
type claimInstanceIDContextKey struct{}

// WithClaimInstanceID returns a context whose claims are stamped with the
// given daemon instance id. An invalid UUID stamps NULL (legacy rows).
func WithClaimInstanceID(ctx context.Context, instanceID pgtype.UUID) context.Context {
	if !instanceID.Valid {
		return ctx
	}
	return context.WithValue(ctx, claimInstanceIDContextKey{}, instanceID)
}

func claimInstanceIDFromContext(ctx context.Context) pgtype.UUID {
	if v, ok := ctx.Value(claimInstanceIDContextKey{}).(pgtype.UUID); ok {
		return v
	}
	return pgtype.UUID{}
}
