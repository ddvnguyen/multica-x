package service

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestAcceptedCommentAgentRunnable_ExternalRefused(t *testing.T) {
	ext := db.Agent{
		Subtype:   "external",
		RuntimeID: pgtype.UUID{},
		UseTiers:  false,
	}
	err := acceptedCommentAgentRunnable(ext)
	if !errors.Is(err, ErrAgentNoRuntime) {
		t.Fatalf("acceptedCommentAgentRunnable(external) = %v, want ErrAgentNoRuntime", err)
	}
	if roleRunEnabledWithFlags(context.Background(), nil, ext) {
		t.Fatal("roleRunEnabledWithFlags(external) = true, want false")
	}
}
