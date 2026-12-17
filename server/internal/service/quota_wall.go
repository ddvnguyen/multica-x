package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// M-993: a Claude 5-hour wall is per upstream account, not per workspace.
// During the 12-16 21:52-22:06 ICT wall six Claude Arc runs fired into the same
// closed account, each paying the full cold-start context cost before failing.
// The existing tier cooldown only gates tier resolution; mentions, assignments
// and delegated-failure recovery on a pinned agent never consult it. This file
// closes that leak at the enqueue boundary.

const (
	// quotaWallLeadTime is the slack after the provider's stated reset before a
	// deferred run is allowed to dispatch. A reset parsed to the minute is a
	// promise, not an observation, so a small margin avoids the first retry
	// landing on the tail of the wall.
	quotaWallLeadTime = 2 * time.Minute

	// quotaWallGateFlag is the operational switch. "log" is the default so the
	// first deploy records the decisions without changing dispatch; "on" defers;
	// "off" skips the check entirely.
	quotaWallGateFlag = "QUOTA_WALL_GATE"

	quotaDeferredContextKey = "quota_wall_deferred"
	quotaActivityAction     = "quota_wall_deferred"
)

// quotaWallGateMode returns the configured mode, defaulting to log-only. An
// unknown value is treated as log rather than as a silent "on": a typo in an
// operational knob must not start deferring real work.
func quotaWallGateMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(quotaWallGateFlag))) {
	case "on":
		return "on"
	case "off":
		return "off"
	default:
		return "log"
	}
}

// quotaAccountKeySuffix maps a runtime to its upstream account. An explicit
// metadata override wins; otherwise the runtime owner stands in for the account
// (the Claude account belongs to a person, so two workspaces owned by the same
// person share it), and a runtime with no owner falls back to its own id.
// The same expression is applied in RecentQuotaWallsForAccount's SQL.
func quotaAccountKeySuffix(rt db.AgentRuntime) string {
	if raw := rt.Metadata; len(raw) > 0 {
		var meta map[string]any
		if json.Unmarshal(raw, &meta) == nil {
			if key, _ := meta["quota_account_key"].(string); strings.TrimSpace(key) != "" {
				return strings.TrimSpace(key)
			}
		}
	}
	if rt.OwnerID.Valid {
		return util.UUIDToString(rt.OwnerID)
	}
	return "runtime:" + util.UUIDToString(rt.ID)
}

// quotaDeferral is the decision for one enqueue. A zero value means "run now".
type quotaDeferral struct {
	fireAt     pgtype.Timestamptz
	resumeAt   time.Time
	accountKey string
	// existing is set when a deferred row for (issue, agent) already covers the
	// wall. The caller returns ErrDuplicatePendingTask instead of inserting a
	// second row, so burst triggers coalesce into one future run.
	existing bool
}

// checkQuotaWall decides whether a non-human trigger must wait out an account
// wall. Human-authored runs always pass: a person asking for work explicitly is
// not the automation flywheel this breaker exists to stop. Every failure is
// soft — an unreadable runtime or a DB hiccup leaves the enqueue unchanged.
func (s *TaskService) checkQuotaWall(ctx context.Context, workspaceID, agentID, issueID, runtimeID pgtype.UUID, humanAction bool) quotaDeferral {
	var none quotaDeferral
	if s == nil || s.Queries == nil || !runtimeID.Valid {
		return none
	}
	mode := quotaWallGateMode()
	if mode == "off" {
		return none
	}
	rt, err := s.Queries.GetAgentRuntime(ctx, runtimeID)
	if err != nil {
		return none
	}
	suffix := quotaAccountKeySuffix(rt)
	resumeAt, walled := s.quotaResumeAt(ctx, rt.Provider, suffix)
	if !walled {
		return none
	}
	d := quotaDeferral{
		resumeAt:   resumeAt,
		accountKey: rt.Provider + ":" + suffix,
		fireAt:     pgtype.Timestamptz{Time: resumeAt.Add(quotaWallLeadTime), Valid: true},
	}
	if humanAction {
		return none
	}

	details := map[string]any{
		"account_key": d.accountKey,
		"resume_at":   resumeAt.UTC().Format(time.RFC3339),
		"fire_at":     d.fireAt.Time.UTC().Format(time.RFC3339),
		"mode":        mode,
		"agent_id":    util.UUIDToString(agentID),
		"issue_id":    util.UUIDToString(issueID),
	}
	if mode == "log" {
		slog.Info("quota_wall_deferred (log mode, not applied)", "details", details)
		return none
	}
	if issueID.Valid && agentID.Valid {
		if existing, err := s.Queries.FindQuotaDeferredTaskForIssueAgent(ctx, db.FindQuotaDeferredTaskForIssueAgentParams{
			IssueID: issueID, AgentID: agentID,
		}); err == nil && existing.ID.Valid {
			d.existing = true
			details["outcome"] = "coalesced"
			s.recordQuotaDeferral(ctx, workspaceID, agentID, issueID, details)
			return d
		}
	}
	s.recordQuotaDeferral(ctx, workspaceID, agentID, issueID, details)
	return d
}

// quotaResumeAt parses the newest quota failure on this account against the
// failed row's own completed_at. Parsing against wall-clock read time would
// roll a dateless "resets 9:10am" to tomorrow once 09:10 has passed, so a wall
// that is still live would be considered clear (M-993 item 1).
func (s *TaskService) quotaResumeAt(ctx context.Context, provider, accountKey string) (time.Time, bool) {
	rows, err := s.Queries.RecentQuotaWallsForAccount(ctx, db.RecentQuotaWallsForAccountParams{
		Provider:    provider,
		AccountKey:  []byte(accountKey),
		QuotaReason: pgtype.Text{String: taskfailure.ReasonAgentProviderQuotaLimit.String(), Valid: true},
	})
	if err != nil {
		return time.Time{}, false
	}
	// Any live window on the account keeps the breaker closed. Taking the
	// latest wall alone would re-open it when an unparsed 429 arrives after a
	// failure that did name a multi-hour reset.
	var latest time.Time
	for _, row := range rows {
		failedAt := row.FailedAt
		if !failedAt.Valid || failedAt.Time.IsZero() {
			failedAt = row.CreatedAt
		}
		if !failedAt.Valid || failedAt.Time.IsZero() {
			continue
		}
		resumeAt := tierCooldownUntil(row.FailureReason.String, row.ErrorText.String, failedAt.Time)
		if resumeAt.After(latest) {
			latest = resumeAt
		}
	}
	if !latest.After(time.Now()) {
		return time.Time{}, false
	}
	return latest, true
}

// recordQuotaDeferral writes the action-level activity the Owner asked for so a
// deferral can be audited and its cost measured. It never fails the enqueue.
func (s *TaskService) recordQuotaDeferral(ctx context.Context, workspaceID, actorID, issueID pgtype.UUID, details map[string]any) {
	if s == nil || s.Queries == nil || !workspaceID.Valid {
		return
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return
	}
	if _, err := s.Queries.CreateActivity(ctx, db.CreateActivityParams{
		ID:          dbid.NewV7(),
		WorkspaceID: workspaceID,
		IssueID:     issueID,
		ActorType:   pgtype.Text{String: "agent", Valid: true},
		ActorID:     actorID,
		Action:      quotaActivityAction,
		Details:     raw,
	}); err != nil && !isNoRowsOrMissingTable(err) {
		slog.Debug("quota wall deferral activity not recorded", "error", err)
	}
}

func isNoRowsOrMissingTable(err error) bool {
	return errors.Is(err, pgx.ErrNoRows)
}

// apply stamps the deferral onto a create params struct, merging the marker
// into its context so the coalescing query can find it later.
func (d quotaDeferral) apply(params *db.CreateAgentTaskParams, extra []byte) {
	if d.fireAt.Valid {
		params.FireAt = d.fireAt
	}
	merged := map[string]any{}
	if len(extra) > 0 {
		_ = json.Unmarshal(extra, &merged)
	}
	merged[quotaDeferredContextKey] = true
	merged["quota_account_key"] = d.accountKey
	merged["quota_wall_resume_at"] = d.resumeAt.UTC().Format(time.RFC3339)
	if raw, err := json.Marshal(merged); err == nil {
		params.ExtraContext = raw
	}
}
