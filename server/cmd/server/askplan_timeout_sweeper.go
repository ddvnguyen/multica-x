package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/moct"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	// askPlanTimeoutSweepInterval is two ticks a minute: the tightest effective
	// timeout is the validator's 60s floor (interactionsMinTimeoutSeconds), so
	// a park escalates no later than ~90s after its deadline, and the default
	// 300s wait lands within half a minute of expiry. Ticks that overlap a
	// slow round are dropped by runPeriodicSweep.
	askPlanTimeoutSweepInterval = 30 * time.Second
	// askPlanTimeoutSweepBatch bounds one round. Live parks are rare — one per
	// parked run — and every candidate older than its timeout is reaped in the
	// same round, so 50 is generous headroom, not a drain rate.
	askPlanTimeoutSweepBatch = 50
)

// runAskPlanTimeoutSweeper is M-131, reshaped by M-709: at ~50% of the
// effective timeout it delivers the human-only inbox reminder (zero agent
// tokens); at the full timeout it either settles a 'wait' card or plan quietly
// (no agent run, no comment) or applies an opt-in 'auto_approve' card's
// declared defaults. Started beside the other background sweepers, bound to
// sweepCtx so shutdown cancels it like the rest.
func runAskPlanTimeoutSweeper(ctx context.Context, queries *db.Queries, taskSvc *service.TaskService) {
	runPeriodicSweep(ctx, askPlanTimeoutSweepInterval, func() {
		handled, err := sweepExpiredAskPlanParks(ctx, queries, taskSvc)
		if err != nil {
			slog.Warn("ask/plan timeout sweeper: round failed", "error", err)
			return
		}
		if handled > 0 {
			slog.Info("ask/plan timeout sweeper: handled overdue parks", "count", handled)
		}
	})
}

// sweepExpiredAskPlanParks is one round over candidates whose evidence is still
// live and still has work to do, oldest park first. A row that fails is logged
// and left for the next tick; it never aborts the round.
func sweepExpiredAskPlanParks(ctx context.Context, queries *db.Queries, taskSvc *service.TaskService) (int, error) {
	handled, _, err := sweepAskPlanParks(ctx, queries, taskSvc)
	return handled, err
}

// sweepAskPlanParks is one round with two independent branches per candidate:
// the M-362 reminder at ~50% of the effective timeout (fires once), and at the
// full timeout either the M-709 silent settle (wait card or plan) or the
// opt-in auto-approve of a question card's declared defaults. The candidate
// set only holds live evidence with work left, so both branches judge against
// the same per-project effective timeout — a card's own timeout_seconds wins
// when it carries one. A row that fails is logged and left for the next tick;
// it never aborts the round.
func sweepAskPlanParks(ctx context.Context, queries *db.Queries, taskSvc *service.TaskService) (handled, reminded int, err error) {
	candidates, err := queries.ListParkedAskPlanSweepCandidates(ctx, askPlanTimeoutSweepBatch)
	if err != nil {
		return 0, 0, err
	}
	// Per-round presence cache: one moct-be read per workspace per round.
	presenceCache := map[string]*moct.Presence{}
	getPresence := func(workspaceID pgtype.UUID) *moct.Presence {
		key := util.UUIDToString(workspaceID)
		if v, ok := presenceCache[key]; ok {
			return v
		}
		var p *moct.Presence
		baseURL := strings.TrimSpace(os.Getenv("MOCT_BASE_URL"))
		if baseURL != "" {
			client, cerr := moct.NewClient(moct.Config{BaseURL: baseURL})
			if cerr == nil {
				pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				if pr, perr := client.Presence(pctx, "multica:ws:"+key); perr == nil {
					p = pr
				}
			}
		}
		presenceCache[key] = p
		return p
	}

	now := time.Now()
	for _, c := range candidates {
		if !c.ParkedAt.Valid {
			// Unreachable: COALESCE over two NOT NULL stamps. Skip rather than
			// treat an unknown clock as expired — never reap what we cannot date.
			continue
		}
		seconds, source := handler.EffectiveAskPlanTimeoutSeconds(c.ProjectSettings, c.WorkspaceSettings)
		cardOverride := c.TimeoutSeconds.Valid
		if cardOverride {
			seconds = int(c.TimeoutSeconds.Int32)
		}
		// Presence-aware ladder applies only to auto_approve cards without an
		// explicit card-level timeout. Fail-conservative: unknown presence
		// (moct-be outage/slow/error) is treated as online.
		if c.CardID.Valid && c.TimeoutAction.String == "auto_approve" && !cardOverride {
			pres := getPresence(c.WorkspaceID)
			online := true
			if pres != nil && pres.State == "offline" {
				online = false
			}
			if online {
				if source == handler.TimeoutSourceDefault {
					seconds = 900
				}
				// project/workspace override wins, even below 900s
			} else {
				seconds = handler.EffectiveAskPlanOfflineTimeoutSeconds(c.WorkspaceSettings)
			}
		}
		elapsed := now.Sub(c.ParkedAt.Time)
		if !c.RemindedAt.Valid && elapsed >= time.Duration(seconds)*time.Second/2 && elapsed < time.Duration(seconds)*time.Second {
			done, rerr := taskSvc.RemindParkedAskPlanTask(ctx, c.TaskID, seconds)
			if rerr != nil {
				slog.Warn("ask/plan timeout sweeper: remind failed",
					"task_id", util.UUIDToString(c.TaskID),
					"issue_id", util.UUIDToString(c.IssueID),
					"error", rerr)
			} else if done {
				reminded++
			}
		}
		if elapsed < time.Duration(seconds)*time.Second {
			continue
		}

		if c.CardID.Valid && c.TimeoutAction.String == "auto_approve" {
			if askPlanTargetClosed(c.IssueStatus, c.ProjectStatus) {
				// The work is closed; apply nothing and stop re-scanning.
				done, serr := taskSvc.SettleParkedAskPlanTask(ctx, c.TaskID, true)
				if serr != nil {
					slog.Warn("ask/plan timeout sweeper: settle closed auto-approve card failed",
						"task_id", util.UUIDToString(c.TaskID),
						"issue_id", util.UUIDToString(c.IssueID),
						"error", serr)
				} else if done {
					handled++
				}
				continue
			}
			done, aerr := taskSvc.AutoApproveParkedQuestionCard(ctx, c.CardID)
			if aerr != nil {
				slog.Warn("ask/plan timeout sweeper: auto-approve failed",
					"task_id", util.UUIDToString(c.TaskID),
					"issue_id", util.UUIDToString(c.IssueID),
					"card_id", util.UUIDToString(c.CardID),
					"error", aerr)
				continue
			}
			if done {
				handled++
			}
			continue
		}

		done, err := taskSvc.SettleParkedAskPlanTask(ctx, c.TaskID, false)
		if err != nil {
			slog.Warn("ask/plan timeout sweeper: settle failed",
				"task_id", util.UUIDToString(c.TaskID),
				"issue_id", util.UUIDToString(c.IssueID),
				"error", err)
			continue
		}
		if done {
			handled++
		}
	}
	return handled, reminded, nil
}

// askPlanTargetClosed reports whether the ask/plan's work is already closed, so
// an auto-approve deadline must not resume it.
func askPlanTargetClosed(issueStatus string, projectStatus pgtype.Text) bool {
	switch issueStatus {
	case "done", "cancelled":
		return true
	}
	if projectStatus.Valid {
		switch projectStatus.String {
		case "cancelled", "completed":
			return true
		}
	}
	return false
}
