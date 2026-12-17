package handler

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TaskFailoverFrom is the S3 (M-853) lineage stamped into a replacement run's
// context: which tier / runtime the run failed over FROM and why. Mirrors the
// shape service.tierFailover writes (context.failover_from).
type TaskFailoverFrom struct {
	TierID    string `json:"tier_id,omitempty"`
	TierName  string `json:"tier_name,omitempty"`
	RuntimeID string `json:"runtime_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// IssueRunStamp is the deterministic bound-identity tier stamp (M-907, M-999)
// carried on issue list / board / inbox / detail responses so TierBadge can
// render without a per-row run fetch. The tier comes from the sticky (issue,
// assignee Role) binding when present, else from the assigned Role's latest
// visible run; it never follows another agent's run on the same issue.
// TierName is the tier's name at READ TIME, batch-hydrated from the workspace
// tier catalog like AgentTaskResponse.TierName (M-660): it is not stored on
// the row, so a rename shows immediately and a deleted tier leaves it empty
// while the id / model fallback still names the run. A nil stamp (no visible
// run, or a legacy single-runtime run) serialises to an absent latest_run key,
// so the three surfaces render nothing extra for plain-Agent runs.
//
// Deliberately absent from service.IssueToMap: issue events carry no run rows,
// and the parity test only requires keys both renderings emit — omitempty
// drops the key from both when there is no stamp. Run WS events patch the run
// side of the cache; a list refetch picks the stamp up.
type IssueRunStamp struct {
	TierID        string            `json:"tier_id,omitempty"`
	TierExplicit  bool              `json:"tier_explicit,omitempty"`
	TierParked    bool              `json:"tier_parked,omitempty"`
	TierName      string            `json:"tier_name,omitempty"`
	ModelOverride string            `json:"model_override,omitempty"`
	RuntimeID     string            `json:"runtime_id,omitempty"`
	FailoverFrom  *TaskFailoverFrom `json:"failover_from,omitempty"`
}

// decodeTaskFailoverFrom reads the S3 lineage out of a run row's context.
// Malformed or empty shapes degrade to nil: the badge simply renders without
// the "switched from" line rather than failing the row.
func decodeTaskFailoverFrom(rawContext []byte) *TaskFailoverFrom {
	if len(rawContext) == 0 {
		return nil
	}
	var envelope struct {
		From *TaskFailoverFrom `json:"failover_from"`
	}
	if err := json.Unmarshal(rawContext, &envelope); err != nil || envelope.From == nil {
		return nil
	}
	from := envelope.From
	if from.TierID == "" && from.TierName == "" && from.RuntimeID == "" && from.Reason == "" {
		return nil
	}
	return from
}

// latestRunStampFromRow maps one ListLatestRunStampsForIssues row to its wire
// stamp. The tier name is left empty here and filled by fillRunStampTierNames
// in one catalog read per page (M-660's "never query per row" rule).
func latestRunStampFromRow(row db.ListLatestRunStampsForIssuesRow) *IssueRunStamp {
	// No tier and no model: a legacy single-runtime run. Emit nothing so the
	// three surfaces render no badge for plain-Agent runs.
	if !row.TierID.Valid && !row.ModelOverride.Valid {
		return nil
	}
	modelOverride := ""
	if row.ModelOverride.Valid {
		modelOverride = row.ModelOverride.String
	}
	return &IssueRunStamp{
		TierID:        uuidToString(row.TierID),
		TierExplicit:  row.TierExplicit,
		TierParked:    row.TierParked,
		ModelOverride: modelOverride,
		RuntimeID:     uuidToString(row.RuntimeID),
		FailoverFrom:  decodeTaskFailoverFrom(row.Context),
	}
}

// latestRunStampsByIssue returns the latest-run stamp per issue id. A stamp
// failure never fails the caller: the rows render without a badge, exactly as
// they did before the stamp existed.
func (h *Handler) latestRunStampsByIssue(ctx context.Context, issueIDs []pgtype.UUID) map[string]*IssueRunStamp {
	stamps := map[string]*IssueRunStamp{}
	if len(issueIDs) == 0 {
		return stamps
	}
	rows, err := h.Queries.ListLatestRunStampsForIssues(ctx, issueIDs)
	if err != nil {
		slog.Warn("latest run stamps failed", "error", err)
		return stamps
	}
	for _, row := range rows {
		if stamp := latestRunStampFromRow(row); stamp != nil {
			stamps[uuidToString(row.IssueID)] = stamp
		}
	}
	return stamps
}

// fillRunStampTierNames fills the read-time tier name on every stamp that
// carries a tier id. One catalog read per page, and none at all when no
// stamped row carries a tier — list endpoints must never query per row, and
// never query for an untiered page (M-660).
func (h *Handler) fillRunStampTierNames(ctx context.Context, wsUUID pgtype.UUID, stamps map[string]*IssueRunStamp) {
	needed := false
	for _, stamp := range stamps {
		if stamp.TierID != "" {
			needed = true
			break
		}
	}
	if !needed || !wsUUID.Valid {
		return
	}
	tiers, err := h.Queries.ListModelTiers(ctx, wsUUID)
	if err != nil {
		// A missing name is cosmetic: the UI falls back to the stamped
		// model or the id prefix. Never fail the list.
		slog.Warn("run stamp tier names failed", "workspace_id", uuidToString(wsUUID), "error", err)
		return
	}
	names := tierNameIndex(tiers)
	for _, stamp := range stamps {
		if stamp.TierID != "" {
			stamp.TierName = names[stamp.TierID]
		}
	}
}

// hydrateIssueRunStamps attaches the latest-run stamp to every response in
// resp that has a visible run. Shared by the list, board (grouped) and
// open-only paths, which all render IssueResponse.
func (h *Handler) hydrateIssueRunStamps(ctx context.Context, wsUUID pgtype.UUID, resp []IssueResponse) {
	ptrs := make([]*IssueResponse, len(resp))
	for i := range resp {
		ptrs[i] = &resp[i]
	}
	h.hydrateIssueRunStampPtrs(ctx, wsUUID, ptrs)
}

// hydrateIssueRunStampPtrs is the pointer core behind hydrateIssueRunStamps,
// for responses nested in group slices (ListGroupedIssues) that cannot be
// passed as one flat slice.
func (h *Handler) hydrateIssueRunStampPtrs(ctx context.Context, wsUUID pgtype.UUID, resp []*IssueResponse) {
	if len(resp) == 0 {
		return
	}
	ids := make([]pgtype.UUID, len(resp))
	for i := range resp {
		ids[i] = parseUUID(resp[i].ID)
	}
	stamps := h.latestRunStampsByIssue(ctx, ids)
	h.fillRunStampTierNames(ctx, wsUUID, stamps)
	for i := range resp {
		if stamp, ok := stamps[resp[i].ID]; ok {
			resp[i].LatestRun = stamp
		}
	}
}

// hydrateInboxRunStamps attaches the latest-run stamp to every inbox row that
// links an issue with a visible run. The archived view shares the row shape,
// so it hydrates through the same helper.
func (h *Handler) hydrateInboxRunStamps(ctx context.Context, wsUUID pgtype.UUID, resp []InboxItemResponse) {
	if len(resp) == 0 {
		return
	}
	ids := make([]pgtype.UUID, 0, len(resp))
	seen := map[string]bool{}
	for i := range resp {
		if resp[i].IssueID == nil || *resp[i].IssueID == "" || seen[*resp[i].IssueID] {
			continue
		}
		seen[*resp[i].IssueID] = true
		ids = append(ids, parseUUID(*resp[i].IssueID))
	}
	stamps := h.latestRunStampsByIssue(ctx, ids)
	h.fillRunStampTierNames(ctx, wsUUID, stamps)
	for i := range resp {
		if resp[i].IssueID == nil {
			continue
		}
		if stamp, ok := stamps[*resp[i].IssueID]; ok {
			resp[i].LatestRun = stamp
		}
	}
}
