package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/moct"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

const (
	ownerReturnDigestSweepInterval = 1 * time.Minute
)

// ownerReturnDigestEnabled reports whether the digest sweeper runs. The Owner
// turned the "Owner returned" notification off, so it is opt-in.
func ownerReturnDigestEnabled() bool {
	return os.Getenv("MULTICA_OWNER_RETURN_DIGEST_ENABLED") == "true"
}

func runOwnerReturnDigestSweeper(ctx context.Context, queries *db.Queries, bus *events.Bus) {
	if !ownerReturnDigestEnabled() {
		return
	}
	runPeriodicSweep(ctx, ownerReturnDigestSweepInterval, func() {
		if emitted, err := sweepOwnerReturnDigest(ctx, queries, bus); err != nil {
			slog.Warn("owner return digest sweeper: round failed", "error", err)
		} else if emitted > 0 {
			slog.Info("owner return digest sweeper: emitted", "count", emitted)
		}
	})
}

// Aliases for callers/tests that use the plural form.
func sweepOwnerReturnDigests(ctx context.Context, queries *db.Queries, bus *events.Bus) (int, error) {
	return sweepOwnerReturnDigest(ctx, queries, bus)
}

func sweepOwnerReturnDigest(ctx context.Context, queries *db.Queries, bus *events.Bus) (int, error) {
	baseURL := strings.TrimSpace(os.Getenv("MOCT_BASE_URL"))
	if baseURL == "" {
		return 0, nil
	}
	client, err := moct.NewClient(moct.Config{BaseURL: baseURL})
	if err != nil {
		return 0, nil
	}
	workspaceIDs, err := queries.ListMoctSweepWorkspaceIDs(ctx)
	if err != nil {
		return 0, err
	}
	emitted := 0
	for _, workspaceID := range workspaceIDs {
		n, err := sweepOwnerReturnDigestWorkspace(ctx, queries, bus, client, workspaceID)
		if err != nil {
			slog.Warn("owner return digest sweeper: workspace failed",
				"workspace_id", util.UUIDToString(workspaceID), "error", err)
			continue
		}
		emitted += n
	}
	return emitted, nil
}

func sweepOwnerReturnDigestWorkspace(ctx context.Context, queries *db.Queries, bus *events.Bus, client *moct.Client, workspaceID pgtype.UUID) (int, error) {
	wsRef := "multica:ws:" + util.UUIDToString(workspaceID)
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	pres, err := client.Presence(pctx, wsRef)
	if err != nil {
		// Fail-conservative: leave stored state untouched so no transition is
		// fabricated during an outage.
		return 0, nil
	}
	state := pres.State
	if state != "online" && state != "offline" {
		// Unrecognized/empty presence: leave stored state untouched so an
		// outage or unknown value cannot overwrite the last known state and
		// mask an offline -> online transition.
		return 0, nil
	}

	stored, err := queries.GetOwnerPresenceState(ctx, workspaceID)
	hasStored := !errorsIsNoRows(err)
	if err != nil && !errorsIsNoRows(err) {
		return 0, err
	}

	now := time.Now()
	// Only an offline row followed by an online read is a return. The very
	// first online read of a workspace seeds the row and reports what is
	// already waiting; a later online read on the same state is a no-op, and
	// an offline read never reports.
	transition := state == "online" && (!hasStored || stored.LastState == "offline")

	// Cards reported are those that arrived while the Owner was away, or
	// everything pending on the seeding read.
	var since time.Time
	if !hasStored || stored.LastState != "offline" {
		since = now
	} else {
		since = stored.LastStateSince.Time
	}

	emitted := 0
	if transition {
		waitCount, err := queries.CountPendingWaitQuestionCardsByWorkspace(ctx, workspaceID)
		if err != nil {
			return 0, err
		}
		planCount, err := queries.CountOpenPlansByWorkspace(ctx, workspaceID)
		if err != nil {
			return 0, err
		}
		autoCount, err := queries.CountAutoDefaultAnsweredCardsSince(ctx, db.CountAutoDefaultAnsweredCardsSinceParams{
			WorkspaceID: workspaceID,
			AnsweredAt:  pgtype.Timestamptz{Time: since, Valid: true},
		})
		if err != nil {
			return 0, err
		}
		totalWait := waitCount + planCount
		if totalWait > 0 || autoCount > 0 {
			recipients, err := queries.ListWorkspaceOwnerUserIDs(ctx, workspaceID)
			if err != nil {
				return 0, err
			}
			details, _ := json.Marshal(map[string]string{
				"since":              since.UTC().Format(time.RFC3339),
				"wait_count":         itoa(totalWait),
				"auto_default_count": itoa(autoCount),
			})
			title := "Owner returned: pending decisions"
			for _, recipient := range recipients {
				item, inserted, err := inbox.Deliver(ctx, queries, bus, inbox.Notification{Params: db.CreateInboxItemParams{
					ID:            dbid.NewV7(),
					WorkspaceID:   workspaceID,
					RecipientType: "member",
					RecipientID:   recipient,
					Type:          "owner_return_digest",
					Severity:      "action_required",
					IssueID:       pgtype.UUID{},
					Title:         title,
					Body:          util.StrToText(""),
					ActorType:     util.StrToText("system"),
					ActorID:       pgtype.UUID{},
					Details:       details,
				}})
				if err != nil {
					slog.Warn("owner return digest: deliver failed", "error", err)
					continue
				}
				if inserted {
					emitted++
					_ = item
				}
			}
		}
	}
	lastDigestAt := pgtype.Timestamptz{}
	if emitted > 0 {
		lastDigestAt = pgtype.Timestamptz{Time: now, Valid: true}
	}
	// lastStateSince marks the start of the current stretch, so the digest's
	// "since" for auto_default cards covers the whole absence. It is kept
	// (not re-stamped) while the state is unchanged, so the seeding read does
	// not pretend the Owner was away for the last sweep interval.
	lastStateSince := pgtype.Timestamptz{Time: now, Valid: true}
	if hasStored && stored.LastState == state {
		lastStateSince = stored.LastStateSince
	}
	if err := queries.UpsertOwnerPresenceState(ctx, db.UpsertOwnerPresenceStateParams{
		WorkspaceID:    workspaceID,
		LastState:      state,
		LastStateSince: lastStateSince,
		LastDigestAt:   lastDigestAt,
	}); err != nil {
		return emitted, err
	}
	_ = transition
	return emitted, nil
}

func errorsIsNoRows(err error) bool {
	return err == pgx.ErrNoRows
}

func itoa(n int64) string {
	// simple
	if n == 0 {
		return "0"
	}
	// use strconv via import? avoid import
	s := ""
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	if neg {
		s = "-" + s
	}
	return s
}
