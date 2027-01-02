package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dshsession"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
	"github.com/multica-ai/multica/server/pkg/skillbundle"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// priorRunTelemetry extracts the S1 (M-667) session-gate telemetry of one
// source run: its last request's context size and its resolved model. Both
// come from the result JSONB stamped by a new daemon; older rows carry
// neither, so context reads 0 (unknown, never small) and the model falls back
// to the task's override ("" when unset, which also reads as unknown).
func priorRunTelemetry(result []byte, modelOverride pgtype.Text) (int64, string) {
	var stamped struct {
		LastContextTokens int64  `json:"last_context_tokens"`
		Model             string `json:"model"`
	}
	if len(result) > 0 {
		_ = json.Unmarshal(result, &stamped)
	}
	model := strings.TrimSpace(stamped.Model)
	if model == "" && modelOverride.Valid {
		model = strings.TrimSpace(modelOverride.String)
	}
	return stamped.LastContextTokens, model
}

// claimFirstOutputTimeoutSec resolves the per-run first-output budget for an
// auto-tier claim (M-919). Explicit picks and tier-less runs return 0 and keep
// the daemon's global watchdog. A tier that cannot be read also returns 0: an
// unknown catalog entry must never shorten the run.
func (h *Handler) claimFirstOutputTimeoutSec(ctx context.Context, task db.AgentTaskQueue, workspaceID string) int {
	if !task.TierID.Valid {
		return 0
	}
	ws, err := parseUUIDStrict(workspaceID)
	if err != nil {
		return 0
	}
	tier, err := h.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID:          task.TierID,
		WorkspaceID: ws,
	})
	if err != nil {
		slog.Warn("daemon claim: load tier for first-output budget failed; using the global watchdog",
			"task_id", uuidToString(task.ID), "tier_id", uuidToString(task.TierID), "error", err)
		return 0
	}
	isWarmResume := task.IsWarmResume
	return service.TierFirstOutputTimeoutSec(tier, task.TierExplicit, isWarmResume)
}

// sanitizeEmbeddedJSON makes a caller-supplied JSONB blob safe to persist. It
// exists because the flat-field sweep above cannot reach inside one: a NUL at
// any depth of the embedded object aborts the whole completion with SQLSTATE
// 22P05 exactly like a top-level one (GH #7098). A blob that does not decode is
// dropped rather than stored — it could not be read on the run row anyway.
func sanitizeEmbeddedJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil
	}
	cleaned, err := json.Marshal(util.SanitizeJSONForPostgres(decoded))
	if err != nil {
		return nil
	}
	return cleaned
}

// runtimeProviderCache caches runtimeID → provider. A runtime's provider is
// fixed for its lifetime, so a positive entry never goes stale; misses (the
// runtime was deleted) are not cached, letting a race with unbinding resolve
// itself. Sized by the number of runtimes the process has ever gated on.
var runtimeProviderCache sync.Map

// taskRuntimeProvider resolves the provider of the runtime a task ran on. The
// transcript path branches on exactly one value — "dsh" — and every other
// value takes the legacy task_message path.
func (h *Handler) taskRuntimeProvider(ctx context.Context, runtimeID pgtype.UUID) string {
	if !runtimeID.Valid {
		return ""
	}
	key := uuidToString(runtimeID)
	if v, ok := runtimeProviderCache.Load(key); ok {
		return v.(string)
	}
	rt, err := h.Queries.GetAgentRuntime(ctx, runtimeID)
	if err != nil {
		// An unresolvable runtime is treated as non-dsh: the legacy path.
		return ""
	}
	provider := strings.ToLower(strings.TrimSpace(rt.Provider))
	runtimeProviderCache.Store(key, provider)
	return provider
}

// threadScopedSessionPolicy reports whether a claim's resolved policy keys
// sessions by comment thread (S3/M-669). A nil policy (an older server), an
// absent field and the issue scope all read as false: the pre-S3 lookup.
func threadScopedSessionPolicy(policy *sessionpolicy.Policy) bool {
	return policy != nil && policy.ThreadScope()
}

// priorSessionThreadFilter returns the thread a thread-scoped resume lookup
// must be limited to. Null for an issue-scoped claim, for a task with no
// comment thread, and for a claim without a resolved policy, which keep the
// issue-level lookup exactly as it was.
func priorSessionThreadFilter(task *db.AgentTaskQueue, policy *sessionpolicy.Policy) pgtype.UUID {
	if !threadScopedSessionPolicy(policy) || !task.CommentThreadID.Valid {
		return pgtype.UUID{}
	}
	return task.CommentThreadID
}

// priorSessionModelFilter returns the model a claim is about to run with, as
// the resume lookup's model preference (M-1009). Null when the task carries
// no usable override: GetLastTaskSession then keeps its plain newest-first
// ordering, and a match against an empty prior_model can never fire.
func priorSessionModelFilter(task *db.AgentTaskQueue) pgtype.Text {
	if !task.ModelOverride.Valid || strings.TrimSpace(task.ModelOverride.String) == "" {
		return pgtype.Text{}
	}
	return task.ModelOverride
}

// linkedPriorSessionCandidate is the newest terminal session on an issue
// explicitly linked to the claiming task's issue (S3-B2/M-138, Rec 1/M-1059).
type linkedPriorSessionCandidate struct {
	issueID           pgtype.UUID
	SessionID         pgtype.Text
	WorkDir           pgtype.Text
	TerminalAt        pgtype.Timestamptz
	runtimeID         pgtype.UUID
	LastContextTokens int64
	PriorModel        string
}

// linkedPriorSession picks the newest terminal session among the issues
// explicitly linked to issueID — its parent and its children, nothing else
// (deterministic relevance v1).
//
// The candidate is chosen from GetLastTaskSession per linked issue on purpose:
// that query already applies the resume guards (poisoned, retired and
// invalid-request rows are skipped), so a session the platform would refuse to
// resume can never reach the daemon as a seed source.
func (h *Handler) linkedPriorSession(ctx context.Context, agentID, issueID, runtimeID pgtype.UUID) (linkedPriorSessionCandidate, bool) {
	ids, err := h.Queries.ListLinkedIssueIDs(ctx, issueID)
	if err != nil || len(ids) == 0 {
		return linkedPriorSessionCandidate{}, false
	}
	candidates := make([]linkedPriorSessionCandidate, 0, len(ids))
	for _, id := range ids {
		prior, err := h.Queries.GetLastTaskSession(ctx, db.GetLastTaskSessionParams{
			AgentID: agentID,
			IssueID: id,
			// A newer session on another runtime must not hide this one's.
			RuntimeID: runtimeID,
		})
		if err != nil {
			continue
		}
		candidates = append(candidates, linkedPriorSessionCandidate{
			issueID:           id,
			SessionID:         prior.SessionID,
			WorkDir:           prior.WorkDir,
			TerminalAt:        prior.TerminalAt,
			runtimeID:         prior.RuntimeID,
			LastContextTokens: prior.LastContextTokens,
			PriorModel:        prior.PriorModel,
		})
	}
	return newestLinkedPriorSession(candidates, runtimeID)
}

// newestLinkedPriorSession ranks the linked issues' last sessions. Sessions on
// another runtime are dropped: a dsh session store is machine-local, and a fork
// that cannot find its parent would fail only after the run had started. A row
// with no terminal timestamp cannot date a warm/cold decision and is dropped
// too, as is one with no session to fork.
func newestLinkedPriorSession(candidates []linkedPriorSessionCandidate, runtimeID pgtype.UUID) (linkedPriorSessionCandidate, bool) {
	var best linkedPriorSessionCandidate
	for _, candidate := range candidates {
		if !candidate.SessionID.Valid || !candidate.TerminalAt.Valid || candidate.runtimeID != runtimeID {
			continue
		}
		if best.SessionID.Valid && !candidate.TerminalAt.Time.After(best.TerminalAt.Time) {
			continue
		}
		best = candidate
	}
	return best, best.SessionID.Valid
}

// dshOwnedTranscript reports whether this task's transcript may be owned by the
// dsh session store: a dsh-runtime task with a session (M-102). The session pointer is pinned mid-run by the existing
// PinTaskSession path, so it is the only reliable signal here.
func (h *Handler) dshOwnedTranscript(ctx context.Context, task db.AgentTaskQueue) bool {
	if h.taskRuntimeProvider(ctx, task.RuntimeID) != "dsh" {
		return false
	}
	return task.SessionID.Valid && strings.TrimSpace(task.SessionID.String) != ""
}

// StepTelemetryRequest is the wire format for step telemetry.
type StepTelemetryRequest struct {
	StepIndex     int               `json:"step_index"`
	EventKind     string            `json:"event_kind"`
	Model         string            `json:"model,omitempty"`
	InputTokens   int64             `json:"input_tokens"`
	OutputTokens  int64             `json:"output_tokens"`
	CacheRead     int64             `json:"cache_read"`
	CacheWrite    int64             `json:"cache_write"`
	DurationMs    int64             `json:"duration_ms"`
	ContextTokens int64             `json:"context_tokens"`
	Metadata      map[string]string `json:"metadata,omitempty"`
}

// ReportStepTelemetry receives step-level telemetry from the daemon.
func (h *Handler) ReportStepTelemetry(w http.ResponseWriter, r *http.Request) {
	taskID := chi.URLParam(r, "taskId")
	if _, ok := h.requireDaemonTaskAccess(w, r, taskID); !ok {
		return
	}

	var req StepTelemetryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.EventKind == "" {
		writeError(w, http.StatusBadRequest, "event_kind is required")
		return
	}

	taskUUID, err := util.ParseUUID(taskID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid task id")
		return
	}

	// Avoid storing JSON "null" for empty metadata.
	var metadataBytes []byte
	if req.Metadata != nil && len(req.Metadata) > 0 {
		metadataBytes, _ = json.Marshal(req.Metadata)
	}

	params := db.CreateTaskStepTelemetryParams{
		TaskID:           taskUUID,
		StepIndex:        int32(req.StepIndex),
		EventKind:        req.EventKind,
		Model:            pgtype.Text{String: req.Model, Valid: req.Model != ""},
		InputTokens:      req.InputTokens,
		OutputTokens:     req.OutputTokens,
		CacheReadTokens:  req.CacheRead,
		CacheWriteTokens: req.CacheWrite,
		DurationMs:       pgtype.Int8{Int64: req.DurationMs, Valid: req.DurationMs > 0},
		ContextTokens:    req.ContextTokens,
		Metadata:         metadataBytes,
	}
	if _, err := h.Queries.CreateTaskStepTelemetry(r.Context(), params); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to persist telemetry")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// int32ArrayElement encodes a tri-state int for the text[] parameters the batch
// insert uses. Empty string is the query's NULL, so an unmeasured byte count
// stays unknown rather than collapsing into zero.
func int32ArrayElement(v *int32) string {
	if v == nil {
		return ""
	}
	return strconv.Itoa(int(*v))
}

// hydrateQueuedRunClaimFences stamps claim_fence onto queued runs that are
// waiting behind another run of the same agent on the same issue (M-769).
//
// One issue-scoped query, and only when the response actually contains a queued
// row, so the common execution-log read (all terminal runs) pays nothing. This
// is display metadata: a lookup failure leaves the rows exactly as they were
// rather than failing the list.
func (h *Handler) hydrateQueuedRunClaimFences(ctx context.Context, issueID pgtype.UUID, resp []AgentTaskResponse) {
	queued := false
	for i := range resp {
		if resp[i].Status == "queued" {
			queued = true
			break
		}
	}
	if !queued {
		return
	}
	fences, err := h.Queries.ListQueuedRunClaimFences(ctx, issueID)
	if err != nil {
		return
	}
	byQueued := make(map[string]db.ListQueuedRunClaimFencesRow, len(fences))
	for _, f := range fences {
		byQueued[uuidToString(f.QueuedTaskID)] = f
	}
	now := time.Now()
	for i := range resp {
		fence, ok := byQueued[resp[i].ID]
		if !ok {
			continue
		}
		var queuedFor int64
		if fence.QueuedCreatedAt.Valid {
			queuedFor = int64(now.Sub(fence.QueuedCreatedAt.Time).Seconds())
			if queuedFor < 0 {
				queuedFor = 0
			}
		}
		resp[i].ClaimFence = &TaskClaimFence{
			BlockedByRunID:   uuidToString(fence.ActiveTaskID),
			BlockedByStatus:  fence.ActiveStatus,
			QueuedForSeconds: queuedFor,
		}
	}
}

// dshSessionQueryParam is the dsh web app's session deep-link parameter
// (M-132 E1). The Multica dsh plugin reads it once at boot and selects that
// Session; dsh's own web client has no session routing of its own (checked at
// dsh a6f2f66c: no pushState, hashchange or query read in packages/client), so
// on a host without the plugin the parameter is inert and the link opens the
// app at its base URL, which is the pre-E1 behaviour.
const dshSessionQueryParam = "dsh_session"

// dshSessionURL builds one run's deep link: the operator's dsh web base URL
// with that run's session id. Empty when the session id is empty. A base that
// is not an absolute URL is returned unchanged — the operator's existing link
// keeps working (no deep link) rather than turning into a broken href.
func dshSessionURL(base, sessionID string) string {
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.TrimRight(base, "/")
	}
	query := u.Query()
	query.Set(dshSessionQueryParam, id)
	u.RawQuery = query.Encode()
	return u.String()
}

// hydrateDshSessionURLs stamps dsh_session_url onto the run rows whose runtime
// is a dsh runtime with a pinned session (M-102). One batched provider lookup
// covers the whole list — the same N+1-avoidance rule the other hydrators
// follow. Display metadata: a lookup failure leaves every row without a link.
//
// The value names the run's own session (M-132 E1), not just the app: two runs
// with distinct sessions get distinct links, so "Open session" lands on the
// trajectory of the run the user clicked instead of the app's last selection.
func (h *Handler) hydrateDshSessionURLs(ctx context.Context, rows []db.AgentTaskQueue, resp []AgentTaskResponse) {
	if h.dshWebURL == "" || len(resp) == 0 {
		return
	}
	ids := make([]pgtype.UUID, 0, len(rows))
	for _, t := range rows {
		if t.RuntimeID.Valid {
			ids = append(ids, t.RuntimeID)
		}
	}
	if len(ids) == 0 {
		return
	}
	runtimes, err := h.Queries.GetAgentRuntimes(ctx, ids)
	if err != nil {
		return
	}
	dshRuntime := make(map[string]bool, len(runtimes))
	for _, rt := range runtimes {
		if strings.EqualFold(strings.TrimSpace(rt.Provider), "dsh") {
			dshRuntime[uuidToString(rt.ID)] = true
		}
	}
	stampDshSessionURLs(rows, resp, dshRuntime, h.dshWebURL)
}

// stampDshSessionURLs writes the per-run deep link onto every row whose runtime
// is a dsh runtime and whose run recorded a session. Pure: the caller owns the
// one provider lookup and the config gate, so the rule itself is unit-testable
// without a database.
func stampDshSessionURLs(rows []db.AgentTaskQueue, resp []AgentTaskResponse, dshRuntime map[string]bool, base string) {
	// The operator's base is kept verbatim: its trailing slash and its path
	// prefix are part of the deployed app's address, so trimming either would
	// point at a different route.
	for i, t := range rows {
		if i >= len(resp) || !dshRuntime[uuidToString(t.RuntimeID)] {
			continue
		}
		if link := dshSessionURL(base, t.SessionID.String); link != "" {
			resp[i].DshSessionURL = link
		}
	}
}

// attachTaskSessionCosts prices each hydrated run under its tier's M-959
// cost regime (service.ComputeSessionCost): token usage summed across the
// run's slices, wall-clock duration from started/completed, host watts from
// runtime telemetry when the tier is local_power, and the active
// tier_session_lease when the tier is hour_quota (M-1015). Best-effort display
// metadata like Usage: failures leave SessionCost nil (the UI renders
// nothing) rather than failing the list. Tier, runtime and lease rows are
// cached per call, so a list costs one query per distinct tier/runtime/lease
// key, not per run.
//
// M-1015: usage-less runs are only skipped for token_quota (where zero tokens
// legitimately prices to zero); hour_quota and local_power still produce a
// breakdown (Freebuff runs emit no task_usage rows).
// M-1015: session_cost is still computed for usage-less hour_quota and
// local_power runs (Freebuff emits no task_usage rows), so this must run
// even when the usage query returned nothing.
func (h *Handler) attachTaskSessionCosts(ctx context.Context, resp []AgentTaskResponse) {
	if h.Queries == nil {
		return
	}
	tiers := map[string]db.ModelTier{}
	runtimes := map[string]service.HostWatts{}
	leases := map[string]*service.LeaseStats{}
	for i := range resp {
		if resp[i].TierID == "" {
			continue
		}
		tier, ok := tiers[resp[i].TierID]
		if !ok {
			id, err := util.ParseUUID(resp[i].TierID)
			if err != nil {
				continue
			}
			row, err := h.Queries.GetModelTierByID(ctx, id)
			if err != nil {
				continue
			}
			tier = row
			tiers[resp[i].TierID] = tier
		}
		model := service.CostModelFromTier(tier.CostModel)
		if len(resp[i].Usage) == 0 && model == service.CostModelTokenQuota {
			continue
		}
		var usage service.Usage
		for _, u := range resp[i].Usage {
			usage.InputTokens += u.InputTokens
			usage.OutputTokens += u.OutputTokens
			usage.CacheReadTokens += u.CacheReadTokens
			usage.CacheWriteTokens += u.CacheWriteTokens
		}
		var durationSec int64
		if resp[i].StartedAt != nil && resp[i].CompletedAt != nil {
			started, serr := time.Parse(time.RFC3339, *resp[i].StartedAt)
			completed, cerr := time.Parse(time.RFC3339, *resp[i].CompletedAt)
			if serr == nil && cerr == nil {
				if d := int64(completed.Sub(started).Seconds()); d > 0 {
					durationSec = d
				}
			}
		}
		var hostWatts *service.HostWatts
		if model == service.CostModelLocalPower && resp[i].RuntimeID != "" {
			watts, cached := runtimes[resp[i].RuntimeID]
			if !cached {
				watts = service.HostWatts{}
				if rid, err := util.ParseUUID(resp[i].RuntimeID); err == nil {
					if rt, rerr := h.Queries.GetAgentRuntime(ctx, rid); rerr == nil {
						watts = service.HostWattsFromTelemetry(rt.HostTelemetry)
					}
				}
				runtimes[resp[i].RuntimeID] = watts
			}
			if watts.Available {
				w := watts
				hostWatts = &w
			}
		}
		var lease *service.LeaseStats
		if model == service.CostModelHourQuota && resp[i].TierMemberID != "" {
			leaseModel := resp[i].ModelOverride
			if leaseModel == "" {
				leaseModel = tier.Model
			}
			key := resp[i].TierMemberID + "|" + leaseModel
			if cached, ok := leases[key]; ok {
				lease = cached
			} else {
				lease = h.activeLeaseForTask(ctx, resp[i].TierMemberID, leaseModel)
				leases[key] = lease
			}
		}
		breakdown := service.ComputeSessionCost(tier.CostModel, tier.CostConfig, usage, durationSec, lease, hostWatts)
		resp[i].SessionCost = &breakdown
	}
}

// activeLeaseForTask loads the unexpired tier_session_lease for a run's
// (tier member, model) and converts it to the router/breakdown LeaseStats.
// A lookup failure or missing row reads as nil (cold) — never invents a sunk
// window.
func (h *Handler) activeLeaseForTask(ctx context.Context, tierMemberID, model string) *service.LeaseStats {
	memberUUID, err := util.ParseUUID(tierMemberID)
	if err != nil {
		return nil
	}
	row, err := h.Queries.OpenTierSessionLease(ctx, db.OpenTierSessionLeaseParams{
		TierMemberID: memberUUID,
		Model:        model,
	})
	if err != nil || !row.ExpiresAt.Valid {
		return nil
	}
	credit := 0.0
	if row.CreditCostUsd.Valid {
		if f, ferr := row.CreditCostUsd.Float64Value(); ferr == nil && f.Valid {
			credit = f.Float64
		}
	}
	window := int64(row.ExpiresAt.Time.Sub(row.StartedAt.Time).Minutes())
	return service.LeaseFromRow(row.StartedAt.Time, row.ExpiresAt.Time, int64(row.TaskCount), int64(row.ActiveSeconds), credit, window)
}

// hasTranscriptRows reports whether a run's daemon stored its transcript as
// rows. A daemon under MESSAGE_SINK=dsh stores only questions.
func hasTranscriptRows(rows []db.TaskMessage) bool {
	for _, m := range rows {
		if m.Type != "question" {
			return true
		}
	}
	return false
}

// dshTranscriptPayloads renders one dsh-owned task's transcript from the dsh
// session store. ok=false means "fall back to the legacy rows" — every
// unreadable state (store unset, invalid session pointer, unreadable session)
// is a fallback, not an error page.
func (h *Handler) dshTranscriptPayloads(ctx context.Context, task db.AgentTaskQueue, taskID, issueID string, rows []db.TaskMessage) ([]protocol.TaskMessagePayload, bool) {
	if !h.dshTranscriptExternal() {
		return nil, false
	}
	sessionID := strings.TrimSpace(task.SessionID.String)
	if !dshsession.ValidateSessionID(sessionID) {
		return nil, false
	}
	workDir := ""
	if task.WorkDir.Valid {
		workDir = strings.TrimSpace(task.WorkDir.String)
	}
	events, err := h.readDshEvents(ctx, sessionID, workDir)
	if err != nil {
		slog.Debug("dsh transcript read fell back to rows", "task_id", taskID, "error", err)
		return nil, false
	}

	// Anchor the session stream after the highest stored row seq so both seq
	// spaces stay disjoint and each read sees an append-only numbering.
	base := 0
	for _, m := range rows {
		if int(m.Seq) > base {
			base = int(m.Seq)
		}
	}
	entries := dshsession.Translate(events)
	if len(entries) == 0 && len(rows) == 0 {
		return nil, false
	}

	resp := make([]protocol.TaskMessagePayload, 0, len(entries)+len(rows))
	for _, m := range rows {
		resp = append(resp, taskMessageToPayload(m, taskID, issueID))
	}
	for _, e := range entries {
		var input map[string]any
		if e.Input != "" {
			_ = json.Unmarshal([]byte(e.Input), &input)
		}
		resp = append(resp, protocol.TaskMessagePayload{
			TaskID:    taskID,
			IssueID:   issueID,
			Seq:       base + e.Seq,
			Type:      e.Type,
			Tool:      e.Tool,
			CallID:    e.CallID,
			Content:   e.Content,
			Input:     input,
			Output:    e.Output,
			CreatedAt: epochMilliToRFC3339(e.CreatedAt),
		})
	}
	return resp, true
}

// epochMilliToRFC3339 formats a dsh event timestamp the way task rows do.
func epochMilliToRFC3339(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
}

// devicePart extracts the host/device component from a stored device_info
// value, which is formatted as "<device>" or "<device> · <version>". Only the
// device part participates in the one-daemon-per-host comparison.
func devicePart(info string) string {
	info = strings.TrimSpace(info)
	if i := strings.Index(info, " · "); i >= 0 {
		return strings.TrimSpace(info[:i])
	}
	return info
}

// secondDaemonAllowed reports whether the operator opted into allowing more
// than one daemon per host in this workspace. Defaults to false.
func (h *Handler) secondDaemonAllowed() bool {
	return h.cfg.AllowSecondDaemonOnHost
}

// ---- M-1225: seam helpers extracted from daemon.go ----

func (h *Handler) mmxAdmitDaemonRegistration(w http.ResponseWriter, r *http.Request, qtx *db.Queries, req DaemonRegisterRequest, wsUUID pgtype.UUID) bool {
	// One daemon per host (Owner directive 2026-12-27): refuse to create a
	// second daemon on a host that already has an online daemon in this
	// workspace, unless the operator opted in. Managed/cloud runtimes are
	// exempt (they are not tied to a single host), and a re-registration of
	// an existing daemon_id is always allowed.
	hasLocalRuntime := false
	for _, rt := range req.Runtimes {
		if rt.RuntimeMode == "local" {
			hasLocalRuntime = true
			break
		}
	}
	if len(req.FailedProfiles) > 0 {
		hasLocalRuntime = true
	}
	if !h.secondDaemonAllowed() && !isQoderManagedDaemonID(req.DaemonID) && hasLocalRuntime {
		daemonRows, err := qtx.ListRuntimeOwnersByDaemon(r.Context(), db.ListRuntimeOwnersByDaemonParams{
			WorkspaceID: wsUUID,
			DaemonID:    strToText(req.DaemonID),
		})
		if err != nil {
			slog.Warn("register: daemon row lookup failed", append(logger.RequestAttrs(r), "error", err)...)
			writeError(w, http.StatusInternalServerError, "failed to register runtime")
			return false
		}
		if len(daemonRows) == 0 {
			allRuntimes, err := qtx.ListAgentRuntimes(r.Context(), wsUUID)
			if err != nil {
				slog.Warn("register: runtime list failed", append(logger.RequestAttrs(r), "error", err)...)
				writeError(w, http.StatusInternalServerError, "failed to register runtime")
				return false
			}
			newDevice := devicePart(req.DeviceName)
			if newDevice != "" {
				for _, rt := range allRuntimes {
					if rt.DaemonID.String == req.DaemonID {
						continue
					}
					if rt.RuntimeMode != "local" {
						continue
					}
					if rt.Status != "online" {
						continue
					}
					if devicePart(rt.DeviceInfo) != newDevice {
						continue
					}
					// A registration that names this online daemon among its
					// legacy identities is an identity migration of that same
					// host, not a second daemon: let it through.
					isLegacyMigration := false
					for _, legacy := range req.LegacyDaemonIDs {
						if strings.EqualFold(strings.TrimSpace(legacy), strings.TrimSpace(rt.DaemonID.String)) {
							isLegacyMigration = true
							break
						}
					}
					if isLegacyMigration {
						continue
					}
					slog.Warn("register: refused second daemon on same host",
						"workspace_id", req.WorkspaceID, "daemon_id", req.DaemonID,
						"existing_daemon_id", rt.DaemonID.String, "device", newDevice)
					writeError(w, http.StatusConflict, fmt.Sprintf(
						"a daemon on this host is already registered in this workspace (daemon_id=%s); add the runtime to that daemon instead of registering a new one",
						rt.DaemonID.String))
					return false
				}
			}
		}
	}
	return true
}

func (h *Handler) mmxPendingModelList(ctx context.Context, pendingModel *ModelListRequest) *protocol.DaemonHeartbeatPendingModelList {
	accounts := resolveModelAccounts(ctx, h.Queries, pendingModel.RuntimeID, pendingModel.Account)
	return &protocol.DaemonHeartbeatPendingModelList{ID: pendingModel.ID, Account: pendingModel.Account, Accounts: accounts}
}

func (h *Handler) mmxPersistHostTelemetryIfPresent(ctx context.Context, runtimeID string, req protocol.DaemonHeartbeatRequestPayload) {
	// M-832: persist host telemetry (best-effort, throttled by caller cadence).
	if req.DiskFreeGB != nil || req.DiskUsedPct != nil || req.Load1 != nil || req.MemAvailGB != nil {
		h.persistHostTelemetry(ctx, runtimeID, req)
	}
}

// Question channel: echo the offer back. Unlike supplements this is not
// persisted — the daemon only needs the answer while it builds this run's
// exec options, and a run whose daemon restarts is already over.
func mmxApplyQuestionCapability(resp *AgentTaskResponse, capabilities []string) {
	for _, c := range capabilities {
		if c == protocol.DaemonCapabilityQuestionsV1 {
			resp.QuestionCapability = protocol.DaemonCapabilityQuestionsV1
			return
		}
	}
}

func (h *Handler) mmxCleanupAgentTaskRun(ctx context.Context, taskID pgtype.UUID) {
	// M-940 S2: revoke temporary web access grants at run end.
	h.RevokeAgentAccessGrantsForTask(ctx, taskID)
	// A completed run can never consume an answer.
	h.expireQuestionsForTask(ctx, taskID)
}

func mmxSetOriginalOutputBytes(payload *protocol.TaskMessagePayload, v pgtype.Int4) {
	if v.Valid {
		payload.OriginalOutputBytes = int64(v.Int32)
	}
}

func (h *Handler) mmxHydrateIssueTaskRows(ctx context.Context, scope string, issueID pgtype.UUID, workspaceID string, tasks []db.AgentTaskQueue, resp []AgentTaskResponse) {
	h.hydrateIssueTimelineTaskStamps(ctx, tasks, resp)
	h.hydrateTaskTierNames(ctx, workspaceID, resp)
	if scope != "subtree" {
		// Only the single-issue read can be fenced by a sibling run of the same
		// agent; the family/subtree reads are coordination views over several
		// issues and would mislabel rows from different fences (M-769).
		h.hydrateQueuedRunClaimFences(ctx, issueID, resp)
	}
	h.hydrateDshSessionURLs(ctx, tasks, resp)
}

// M-102: a dsh-runtime task under MESSAGE_SINK=dsh keeps its transcript in
// the dsh session store, not the task_message table.
// Render from the session when the store is configured and the session is
// readable, appending this task's stored rows (its questions — the only
// control-plane rows a sunk task writes) after the session stream, so the
// parked-question card still has its row. The session read is anchored
// after the highest row seq, keeping the stream append-only across reads:
// `since` paging stays meaningful while a run is in flight. Any failure to
// read the store (not configured, session not yet created, truncated read)
// falls back to the plain rows below rather than failing the dialog.
func (h *Handler) mmxWriteDshTranscript(w http.ResponseWriter, r *http.Request, task db.AgentTaskQueue, taskUUID pgtype.UUID, taskID, issueID string, messages []db.TaskMessage) bool {
	if !h.dshOwnedTranscript(r.Context(), task) {
		return false
	}
	// A `since` page can miss the earlier rows that prove this run reports
	// its own transcript, so judge from the whole set.
	rows := messages
	if r.URL.Query().Get("since") != "" && !hasTranscriptRows(rows) {
		if all, err := h.listTaskMessages(r.Context(), taskUUID); err == nil && hasTranscriptRows(all) {
			rows = all
		}
	}
	if hasTranscriptRows(rows) {
		return false
	}
	// Fall through to the plain rows: the session would duplicate them.
	if payloads, ok := h.dshTranscriptPayloads(r.Context(), task, taskID, issueID, messages); ok {
		writeJSON(w, http.StatusOK, payloads)
		return true
	}
	return false
}

// M-351: tier-stamped tasks resolved their runtime at enqueue, so the
// agent's current single runtime must not refuse delivery. Owner and
// visibility checks below still run.
func mmxClaimRuntimeMatchesAgent(agent db.Agent, task db.AgentTaskQueue) bool {
	return agent.RuntimeID == task.RuntimeID || task.TierID.Valid
}

func (h *Handler) mmxApplyClaimFirstOutputTimeout(ctx context.Context, task *db.AgentTaskQueue, workspaceID string, resp *AgentTaskResponse) {
	// M-919: an auto-tier claim carries its per-tier silence budget so the
	// daemon can fail a silent/refusing tier in 30s (cloud) / 120s (local)
	// instead of the global 150s, while explicit picks stay untouched.
	resp.FirstOutputTimeoutSec = h.claimFirstOutputTimeoutSec(ctx, *task, workspaceID)
}

func (h *Handler) mmxApplyClaimPolicyAndRole(ctx context.Context, resp *AgentTaskResponse, task *db.AgentTaskQueue, runtime db.AgentRuntime, agent db.Agent) (service.RoleComposition, *claimBuildFailure) {
	// S2 (M-684): resolve the session-management settings for this run once,
	// server-side, so every daemon gets the same Agent > Runtime > built-ins
	// answer and none of them re-implements the precedence. Sent on every
	// claim; an older daemon ignores the field.
	var claimTier *db.ModelTier
	if task.TierID.Valid {
		if tier, tierErr := h.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{ID: task.TierID, WorkspaceID: runtime.WorkspaceID}); tierErr == nil {
			claimTier = &tier
		} else {
			slog.Warn("claim: model tier unavailable for session policy resolution",
				"task_id", uuidToString(task.ID), "tier_id", uuidToString(task.TierID), "error", tierErr)
		}
	}
	if h.mmxSessionPolicyEnabled(ctx) {
		resp.EffectiveSessionPolicy = resolveEffectiveSessionPolicy(runtime, agent, claimTier, task.ModelOverride.String)
	}
	// M-499 slice 3: an Agent that implements a Role inherits the Role's
	// instructions and enabled skills. Resolve it once here so the instruction
	// and skill paths below compose from the same, already-authorized Role.
	// A missing/inaccessible Role is fatal: dispatch must never fall back to a
	// Role-less payload that hashes and validates like a complete one.
	composition, err := h.TaskService.ResolveRoleComposition(ctx, agent)
	if err != nil {
		slog.Error("daemon claim: implemented role unavailable; refusing dispatch",
			"task_id", uuidToString(task.ID), "agent_id", uuidToString(task.AgentID), "error", err)
		return composition, h.failClaimedTaskBeforeLaunch(
			ctx, task,
			"This agent implements a Role that is no longer available to its owner. Restore the Role or clear the link, then retry the task.",
			taskfailure.ReasonInvalidTaskIdentity,
			"error_role_unavailable", http.StatusConflict, "implemented role unavailable at claim",
		)
	}
	return composition, nil
}

func (h *Handler) mmxResolveClaimAccount(ctx context.Context, task *db.AgentTaskQueue, runtime db.AgentRuntime, agent db.Agent) (string, string, claimAccount, *claimBuildFailure) {
	// Resolve the workspace account for freebuff-desktop runtimes (M-153).
	// Credentials stay on the daemon machine: only the endpoint and the
	// credential_ref travel, never a secret. A `specific` account that is gone
	// or disabled fails the task here instead of letting it run on whatever
	// account the runtime defaults to; `any` picks the least busy account.
	//
	// `default` means "no account" unless the runtime pins one (M-203): then the
	// agent falls back to the runtime's `default_account_id`, resolved with the
	// same rules as `specific` (M-153) and failing just as closed.
	accountMode := agent.AccountMode
	if accountMode == "" {
		accountMode = accountModeDefault
	}
	var claimAcct claimAccount
	hasAccount := false
	if accountMode != accountModeDefault {
		acct, ok, accErr := h.resolveClaimAccount(ctx, agent)
		switch {
		case errors.Is(accErr, errAccountUnavailable):
			return "", "", claimAcct, h.failClaimedTaskBeforeLaunch(ctx, task,
				"The account selected for this agent is no longer available (deleted, disabled or not a freebuff-desktop account). Pick another account in the agent settings.",
				taskfailure.ReasonEnvironmentPrepareFailed, "account_unavailable", http.StatusConflict, "agent account unavailable")
		case accErr != nil:
			return "", "", claimAcct, h.rejectClaimSourceLoad(ctx, task, accErr, "account", "")
		}
		claimAcct, hasAccount = acct, ok
	} else {
		acct, ok, accErr := h.resolveRuntimeDefaultAccount(ctx, agent, runtime)
		switch {
		case errors.Is(accErr, errAccountUnavailable):
			return "", "", claimAcct, h.failClaimedTaskBeforeLaunch(ctx, task,
				"The runtime's default account is no longer available (deleted, disabled, disconnected or owned by another runtime). Pick another default on the runtime page, or set this agent to a specific account.",
				taskfailure.ReasonEnvironmentPrepareFailed, "account_unavailable", http.StatusConflict, "runtime default account unavailable")
		case accErr != nil:
			return "", "", claimAcct, h.rejectClaimSourceLoad(ctx, task, accErr, "account", "")
		case ok:
			claimAcct, hasAccount = acct, true
		}
	}
	accountID := ""
	if hasAccount {
		accountID = uuidToString(claimAcct.ID)
		// Record the account on the queue row: it is the lease marker that
		// makes concurrent claims see this account as busy.
		if _, err := h.Queries.SetAgentTaskQueueAccount(ctx, db.SetAgentTaskQueueAccountParams{
			ID: task.ID, AccountID: claimAcct.ID,
		}); err != nil {
			slog.Warn("daemon claim: record task account failed",
				"task_id", uuidToString(task.ID), "account_id", accountID, "error", err)
		}
	}
	return accountMode, accountID, claimAcct, nil
}

func mmxApplyClaimAgentAccount(a *TaskAgentData, mode, id string, acct claimAccount) {
	if a == nil {
		return
	}
	a.AccountMode = mode
	a.AccountID = id
	a.AccountEndpoint = acct.Endpoint
	a.AccountCredentialRef = acct.CredentialRef
	a.AccountDaemonID = acct.DaemonAccountID
}

func (h *Handler) mmxApplyClaimTierStamp(ctx context.Context, task *db.AgentTaskQueue, runtime db.AgentRuntime, agent db.Agent, resp *AgentTaskResponse) {
	if resp.Agent == nil {
		return
	}
	mmxApplyClaimAgentRole(resp.Agent, agent)
	// M-351: a tier-stamped task carries its enqueue-time model/thinking/
	// service-tier selection on the row. The stamp wins over the agent
	// columns: the agent is a position and its single runtime/model is only
	// the fallback for use_tiers=false runs. Thinking/service overrides apply
	// to every provider; ModelOverride keeps its existing openclaw-only wire
	// meaning, falling back to the agent's persistent override when the task
	// carries none.
	if task.ModelOverride.Valid && task.ModelOverride.String != "" {
		resp.Agent.Model = task.ModelOverride.String
	}
	if task.ThinkingLevelOverride.Valid && task.ThinkingLevelOverride.String != "" {
		resp.Agent.ThinkingLevel = task.ThinkingLevelOverride.String
	}
	if task.ServiceTierOverride.Valid && task.ServiceTierOverride.String != "" {
		resp.Agent.ServiceTier = task.ServiceTierOverride.String
	}
	// M-800: fold the resolved tier's custom_args after the agent's own
	// args. Every stamp path (auto, explicit, role) records TierID, so a
	// claim-time read covers them all and a tier edit lands on the next
	// claim with nothing restarted. The save path already restricts
	// custom_args to antigravity tiers; the claim runtime is re-checked
	// here so a tier rebound to another provider never leaks --agent onto
	// the wrong CLI. The daemon's per-provider filterCustomArgs still runs
	// at launch, so a tier without custom_args launches exactly as today.
	if task.TierID.Valid {
		if tier, terr := h.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
			ID:          task.TierID,
			WorkspaceID: agent.WorkspaceID,
		}); terr != nil {
			slog.Warn("daemon claim: load tier custom_args failed; launching with agent args only",
				"task_id", uuidToString(task.ID), "tier_id", uuidToString(task.TierID), "error", terr)
		} else if tierArgs := parseCustomArgsJSON(tier.CustomArgs); len(tierArgs) > 0 {
			if runtime.Provider != "antigravity" {
				slog.Warn("daemon claim: tier custom_args skipped: claim runtime is not antigravity",
					"task_id", uuidToString(task.ID), "tier_id", uuidToString(task.TierID),
					"tier", tier.Name, "provider", runtime.Provider)
			} else {
				resp.Agent.CustomArgs = append(resp.Agent.CustomArgs, tierArgs...)
			}
		}
	}
}

func mmxApplyClaimModelOverride(resp *AgentTaskResponse, task db.AgentTaskQueue, provider string, agentConfig []byte) {
	if task.ModelOverride.Valid && task.ModelOverride.String != "" {
		resp.ModelOverride = task.ModelOverride.String
	} else if provider == "openclaw" {
		resp.ModelOverride = openclawModelOverride(agentConfig)
	}
}

func mmxCountWorkspaceSkillRefs(refs []service.AgentSkillRefData) int {
	n := 0
	for _, ref := range refs {
		if ref.Source == skillbundle.SourceWorkspace {
			n++
		}
	}
	return n
}

// M-1071: a one-line, constant-size cue so deferred skills stay discoverable
// without hydrating their frontmatter into this run. Appended after the
// Mika composition so it cannot be overwritten by a later layer.
// Quick-create carries no skills (MUL-11485), so it gets no pointer either.
func (h *Handler) mmxAppendDeferredSkillHint(ctx context.Context, resp *AgentTaskResponse, agent db.Agent, hydrated int, quickCreate bool) {
	if quickCreate || resp.Agent == nil {
		return
	}
	if hint := h.TaskService.MmxDeferredSkillHint(ctx, agent.WorkspaceID, hydrated); hint != "" {
		resp.Agent.Instructions += "\n\n" + hint
	}
}

func mmxApplyClaimIssueText(resp *AgentTaskResponse, issue db.Issue) {
	// The title/description travel on the claim so a run with no trigger
	// comment still has text for the pre-run memory recall query (M-625).
	resp.IssueTitle = issue.Title
	if issue.Description.Valid {
		resp.IssueDescription = issue.Description.String
	}
}

func (h *Handler) mmxPopulateClaimDecisionRecords(ctx context.Context, resp *AgentTaskResponse, issue db.Issue, task *db.AgentTaskQueue) {
	if records, err := h.Queries.ListCurrentIssueDecisionRecords(ctx, db.ListCurrentIssueDecisionRecordsParams{
		WorkspaceID: issue.WorkspaceID,
		IssueID:     issue.ID,
	}); err != nil {
		slog.Warn("task claim: failed to load current issue decisions for prompt injection",
			"task_id", uuidToString(task.ID), "issue_id", uuidToString(issue.ID), "error", err)
	} else {
		for _, record := range records {
			resp.DecisionRecords = append(resp.DecisionRecords, TaskDecisionRecordData{
				ID: uuidToString(record.ID), Problem: record.Problem, Decided: record.Decided, Rationale: record.Rationale, Scope: "issue",
				OwnerQuote: record.OwnerQuote,
			})
		}
	}
	if issue.ProjectID.Valid {
		if records, err := h.Queries.ListCurrentProjectDecisionRecords(ctx, db.ListCurrentProjectDecisionRecordsParams{WorkspaceID: issue.WorkspaceID, ProjectID: issue.ProjectID}); err != nil {
			slog.Warn("task claim: failed to load current project decisions for prompt injection", "task_id", uuidToString(task.ID), "issue_id", uuidToString(issue.ID), "error", err)
		} else {
			for _, record := range records {
				resp.DecisionRecords = append(resp.DecisionRecords, TaskDecisionRecordData{ID: uuidToString(record.ID), Problem: record.Problem, Decided: record.Decided, Rationale: record.Rationale, Scope: "project", OwnerQuote: record.OwnerQuote})
			}
		}
	}
}

func mmxApplyRerunPriorTelemetry(resp *AgentTaskResponse, src db.AgentTaskQueue) {
	// A parked source (ask/plan) is the one rerun that continues the
	// conversation the human just answered, and it is the one source
	// with no terminal timestamp: blocked is not terminal, so there is
	// no completed_at to date the session's end. Flag it so the dsh
	// session-start decision resumes it rather than calling a warmth
	// it cannot have (S1-A1/M-177).
	resp.PriorSessionPinned = src.Status == "blocked"
	// S1 (M-667): the gate judges this source's own telemetry,
	// not the newest row's. A completed source stamped by a
	// new daemon carries exact context/model; older sources
	// fall back to the task's override (model) and unknown
	// (context), which keeps pre-S1 behaviour.
	resp.PriorSessionContextTokens, resp.PriorSessionModel = priorRunTelemetry(src.Result, src.ModelOverride)
	if src.CompletedAt.Valid {
		resp.PriorSessionEndedAt = src.CompletedAt.Time.UTC().Format(time.RFC3339)
	}
}

func mmxPriorSessionLookupParams(task *db.AgentTaskQueue, policy *sessionpolicy.Policy) db.GetLastTaskSessionParams {
	return db.GetLastTaskSessionParams{
		AgentID:         task.AgentID,
		IssueID:         task.IssueID,
		RuntimeID:       task.RuntimeID,
		CommentThreadID: priorSessionThreadFilter(task, policy),
		Model:           priorSessionModelFilter(task),
	}
}

// Same rule as the rerun path: date the deltas from the run
// this session belongs to. GetLastTaskSession skips poisoned
// and retired sessions, so `prior` can be an older run than
// the newest one on the issue; it also accepts failed and
// cancelled rows, which keep the session resumable but prove
// nothing about delivery (MUL-7344).
func mmxApplyPriorTaskSession(resp *AgentTaskResponse, prior db.GetLastTaskSessionRow) {
	// S3-B2 (M-138): the dsh seeded-session decision measures
	// cache warmth from when this session's run ended, not from
	// the new trigger — an issue can sit untouched for hours and
	// its provider cache still expire. Unset on rows that never
	// recorded a terminal timestamp, which reads as "age
	// unknown" and can never be called warm.
	if prior.TerminalAt.Valid {
		resp.PriorSessionEndedAt = prior.TerminalAt.Time.UTC().Format(time.RFC3339)
	}
	// S1 (M-667): per-run telemetry for the unified session
	// gate. Zero/empty reads as unknown (old daemons, failed
	// rows); the gate then skips the ceiling/model checks and
	// keeps pre-S1 behaviour for that row.
	resp.PriorSessionContextTokens = prior.LastContextTokens
	resp.PriorSessionModel = prior.PriorModel
}

// M-1009 follow-up: the keyed lookup above hides cross-runtime
// sessions entirely, but PriorWorkDir has always been offered
// best-effort regardless of runtime (the rerun-path contract; an
// auto-retry after a runtime move continues in the parent's
// workdir). When no same-runtime session exists, fall back to
// the newest prior row for the workdir only — PriorSessionID
// stays empty, so nothing resumes cross-runtime.
func (h *Handler) mmxApplyPriorWorkDirFallback(ctx context.Context, task *db.AgentTaskQueue, policy *sessionpolicy.Policy, resp *AgentTaskResponse) {
	if resp.PriorWorkDir != "" {
		return
	}
	if prior, err := h.Queries.GetLastTaskSession(ctx, db.GetLastTaskSessionParams{
		AgentID:         task.AgentID,
		IssueID:         task.IssueID,
		CommentThreadID: priorSessionThreadFilter(task, policy),
	}); err == nil && prior.SessionID.Valid && prior.WorkDir.Valid {
		resp.PriorWorkDir = prior.WorkDir.String
	}
}

// S3 (M-669): under the thread scope a run on a NEW comment thread
// forks the issue's own warm session instead of starting cold.
// Resolved here, server-side, so the parent carries the same resume
// guards as the thread lookup (GetLastTaskSession skips poisoned
// and retired sessions) and the daemon only has to judge warmth.
// The claim's PriorWorkDir also points at the parent's workdir when
// nothing else set it: the fork needs the parent's cwd, and
// PriorSessionID stays empty so the brief never claims a resume
// this run does not have.
// A task with no comment thread was already looked up issue-wide
// above, so there is no separate parent to fetch.
func (h *Handler) mmxApplyForkParentSession(ctx context.Context, task *db.AgentTaskQueue, resp *AgentTaskResponse) {
	if !threadScopedSessionPolicy(resp.EffectiveSessionPolicy) || !task.CommentThreadID.Valid {
		return
	}
	if parent, err := h.Queries.GetLastTaskSession(ctx, db.GetLastTaskSessionParams{
		AgentID:   task.AgentID,
		IssueID:   task.IssueID,
		RuntimeID: task.RuntimeID,
	}); err == nil && parent.SessionID.Valid && parent.RuntimeID == task.RuntimeID {
		resp.PriorForkParentSessionID = parent.SessionID.String
		resp.PriorForkParentWorkDir = parent.WorkDir.String
		if parent.TerminalAt.Valid {
			resp.PriorForkParentEndedAt = parent.TerminalAt.Time.UTC().Format(time.RFC3339)
		}
		resp.PriorForkParentContextTokens = parent.LastContextTokens
		resp.PriorForkParentModel = parent.PriorModel
		if resp.PriorWorkDir == "" && parent.WorkDir.Valid {
			resp.PriorWorkDir = parent.WorkDir.String
		}
	}
}

// S3-B2 (M-138): a dsh run with no resumable session on its own issue
// is seeded from the newest terminal session on an explicitly linked
// issue (parent or child) — GetLastTaskSession applies the resume
// guards; the link is the whole rule, and a same-issue session wins.
func (h *Handler) mmxApplyLinkedPriorSession(ctx context.Context, task *db.AgentTaskQueue, resp *AgentTaskResponse) {
	if resp.PriorSessionID != "" || h.taskRuntimeProvider(ctx, task.RuntimeID) != "dsh" {
		return
	}
	if linked, ok := h.linkedPriorSession(ctx, task.AgentID, task.IssueID, task.RuntimeID); ok {
		resp.LinkedPriorSessionID = linked.SessionID.String
		resp.LinkedPriorSessionIssueID = uuidToString(linked.issueID)
		resp.LinkedPriorSessionEndedAt = linked.TerminalAt.Time.UTC().Format(time.RFC3339)
		resp.LinkedPriorSessionWorkDir = linked.WorkDir.String
	}
}

func (h *Handler) mmxHydrateClaimContextCursors(ctx context.Context, task *db.AgentTaskQueue, resp *AgentTaskResponse) {
	// M-830: hydrate the committed turn-prompt cursor for a resumed session so
	// the daemon can run in delta mode. Best-effort: a missing row or a DB
	// error leaves the field nil, which the daemon reads as "no cursor" and
	// selects init. Keyed by (workspace, provider, session); provider comes
	// from the runtime that will execute this task.
	if resp.PriorSessionID != "" && resp.WorkspaceID != "" {
		provider := h.taskRuntimeProvider(ctx, task.RuntimeID)
		if provider == "" {
			provider = "dsh"
		}
		if rows, err := h.Queries.GetSessionContextCursorBySession(ctx, db.GetSessionContextCursorBySessionParams{
			WorkspaceID: parseUUID(resp.WorkspaceID),
			Provider:    provider,
			SessionID:   resp.PriorSessionID,
		}); err == nil && len(rows) > 0 {
			cursor := make(map[string]string, len(rows))
			for _, row := range rows {
				cursor[row.Part] = row.Hash
			}
			resp.ContextCursor = cursor
		}
	}
	if resp.PriorForkParentSessionID != "" && resp.WorkspaceID != "" {
		provider := h.taskRuntimeProvider(ctx, task.RuntimeID)
		if provider == "" {
			provider = "dsh"
		}
		if rows, err := h.Queries.GetSessionContextCursorBySession(ctx, db.GetSessionContextCursorBySessionParams{
			WorkspaceID: parseUUID(resp.WorkspaceID),
			Provider:    provider,
			SessionID:   resp.PriorForkParentSessionID,
		}); err == nil && len(rows) > 0 {
			cursor := make(map[string]string, len(rows))
			for _, row := range rows {
				cursor[row.Part] = row.Hash
			}
			resp.PriorForkParentContextCursor = cursor
		}
	}
}

func (h *Handler) mmxApplyClaimIdentityDefault(resp *AgentTaskResponse) {
	// M-940 S1: default to fail-closed (identity on) when the App is enabled,
	// so a failed workspace read at claim does not fall back to host identity.
	resp.AgentGitHubIdentity = agentGitHubIdentityEnabled(h.MMXAgent.Enabled(), "")
}

// Fork M-830/M-831: workspace context already set above
func (h *Handler) mmxApplyClaimWorkspace(ctx context.Context, resp *AgentTaskResponse, ws db.Workspace, runtime db.AgentRuntime, composition service.RoleComposition) {
	// M-940 S1: gate the per-run mmx-agent GitHub identity on the App being
	// configured and the workspace not using the managed bot identity.
	resp.AgentGitHubIdentity = agentGitHubIdentityEnabled(h.MMXAgent.Enabled(), resp.AgentGitIdentityMode)
	applyClaimMemoryScopeMMX(resp, ws, composition)
	// M-832: scoped machine status assembly (best-effort).
	resp.MachineStatus = h.assembleTaskMachineStatus(ctx, runtime, ws, h.cfg.ServerVersion, h.cfg.ServerCommit)
}

func (h *Handler) mmxLoadSkillComposition(w http.ResponseWriter, r *http.Request, task *db.AgentTaskQueue) (db.Agent, service.RoleComposition, bool) {
	// M-499 slice 3: a Role-implementing Agent advertises the Role's skills in
	// its claim refs, so the resolve path must authorize against the same
	// composed set. A Role that disappeared after claim fails closed here
	// instead of resolving to a partial, valid-looking bundle set.
	taskAgent, err := h.Queries.GetAgent(r.Context(), task.AgentID)
	if err != nil {
		slog.Error("resolve skill bundles: load task agent failed",
			"task_id", uuidToString(task.ID), "agent_id", uuidToString(task.AgentID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load task agent")
		return taskAgent, service.RoleComposition{}, false
	}
	composition, err := h.TaskService.ResolveRoleComposition(r.Context(), taskAgent)
	if err != nil {
		slog.Error("resolve skill bundles: implemented role unavailable",
			"task_id", uuidToString(task.ID), "agent_id", uuidToString(task.AgentID), "error", err)
		writeError(w, http.StatusConflict, "implemented role unavailable")
		return taskAgent, composition, false
	}
	return taskAgent, composition, true
}

// M-359: scoped can hold several tier slots of one agent; the comment
// is handled unless EVERY slot blocked.
func mmxCommentDispatchHandled(enqueued map[string]commentEnqueueResult, scoped []commentAgentTrigger) (bool, DispatchReasonCode) {
	handled := false
	blockedReason := ReasonInternalError
	for _, trigger := range scoped {
		res := enqueued[commentEnqueueResultKey(trigger)]
		if res.status != DispatchBlocked {
			handled = true
			break
		}
		blockedReason = res.reason
	}
	return handled, blockedReason
}

func (h *Handler) mmxRoutePromptPolicyRefusal(w http.ResponseWriter, r *http.Request, taskID, workspaceID string, req TaskCompleteRequest) bool {
	// M-729: same re-route for a provider usage-policy refusal (Freebuff
	// declines agent-driven jobs with "did not send this message to the model
	// ... Driven by another agent", reported as the run's "answer"). A
	// current daemon classifies this before calling /complete; an old one
	// would otherwise persist the refusal as the agent's reply AND keep the
	// dead session as the resume pointer. req.RetiredSessionID stays as the
	// caller sent it: a current daemon already retired the session, an old
	// one sends nothing and the fail path below still records the
	// resume-unsafe reason.
	if !taskfailure.PromptPolicyRefusedCompletion(req.Output) {
		return false
	}
	slog.Warn("complete task: output is a provider usage-policy refusal, recording as failed",
		"task_id", taskID,
		"failure_reason", taskfailure.ReasonPromptPolicyRefused,
	)
	h.failTask(w, r, taskID, workspaceID, protocol.TaskFailRequest{
		Error:              req.Output,
		FailureReason:      string(taskfailure.ReasonPromptPolicyRefused),
		SessionID:          req.SessionID,
		WorkDir:            req.WorkDir,
		DurableWorkDir:     req.DurableWorkDir,
		BranchName:         req.BranchName,
		RetiredSessionID:   req.RetiredSessionID,
		SessionStartReason: req.SessionStartReason,
	})
	return true
}

// M-830: commit the turn-prompt cursor only on terminal completion, keyed
// by (workspace, provider, session). Never at claim, so crashes and mid-run
// retries never advance it past what the model saw. Best-effort: a failure
// here only loses observability for the next resumed turn.
func (h *Handler) mmxCommitSessionContextCursor(ctx context.Context, task *db.AgentTaskQueue, workspaceID, taskID string, req TaskCompleteRequest) {
	if task == nil || req.SessionID == "" || len(req.ContextCursor) == 0 {
		return
	}
	provider := req.Provider
	if provider == "" {
		provider = h.taskRuntimeProvider(ctx, task.RuntimeID)
	}
	if provider == "" {
		provider = "dsh"
	}
	for part, hash := range req.ContextCursor {
		if err := h.Queries.UpsertSessionContextCursor(ctx, db.UpsertSessionContextCursorParams{
			WorkspaceID: parseUUID(workspaceID),
			Provider:    provider,
			SessionID:   req.SessionID,
			Part:        part,
			Hash:        hash,
			ComposedAt:  pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
		}); err != nil {
			slog.Warn("complete task: failed to upsert session context cursor",
				"task_id", taskID, "part", part, "error", err)
		}
	}
}

// M-279: if the run ended cleanly without moving the issue or arming a
// wakeup, queue one continuation run instead of leaving the card idle.
func (h *Handler) mmxContinueUnfinishedStepReminder(ctx context.Context, task *db.AgentTaskQueue) string {
	if task == nil {
		return ""
	}
	return h.TaskService.DecideContinueUnfinishedStep(ctx, *task).Reminder
}

func (h *Handler) mmxFailedIssueRunReminder(ctx context.Context, task *db.AgentTaskQueue) string {
	if task == nil {
		return ""
	}
	return h.TaskService.DecideFailedIssueRun(ctx, *task).Reminder
}

func writeTaskResponseWithReminder(w http.ResponseWriter, task db.AgentTaskQueue, workspaceID, reminder string) {
	response := taskToResponse(task, workspaceID)
	response.ContinuationReminder = reminder
	writeJSON(w, http.StatusOK, response)
}
