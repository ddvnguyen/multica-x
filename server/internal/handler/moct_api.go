package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/moctapi"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dshsession"
)

// ProxyMoct forwards the closed MOCT read/approval allow-list after resolving
// the caller's workspace membership. Scope and actor values are never accepted
// from the browser. Every human write — create, approve, retract, purge and the
// owner presence heartbeat — is human-only on top of owner/admin: agent task
// tokens bind X-User-ID to the runtime owner's user, so a member check alone
// would let an agent file human-authored notes or approve/retract records that
// skip the approval gate. The machine credential is refused even when the
// agent's owner is an admin (M-570 create/purge/heartbeat, M-1167 approve and
// retract too). The proxy then attaches the caller's human bearer credential
// from MOCT_HUMAN_TOKENS so moct-be derives the actor from the credential
// instead of the request body (M-1167).
func (h *Handler) ProxyMoct(w http.ResponseWriter, r *http.Request) {
	workspaceID := chi.URLParam(r, "id")
	member, ok := h.requireWorkspaceMember(w, r, workspaceID, "workspace not found")
	if !ok {
		return
	}
	machine := isMachineCredentialActor(r)
	if machine && isMoctHumanWriteRequest(r) {
		writeError(w, http.StatusForbidden, "memory writes and owner presence heartbeats need a human member with owner or admin role")
		return
	}
	identity := moctapi.Identity{
		WorkspaceID: workspaceID,
		ActorID:     uuidToString(member.UserID),
		Admin:       isWorkspaceAdmin(member),
		IsOwner:     member.Role == "owner",
		Machine:     machine,
	}
	identity.AgentInWorkspace = func(ctx context.Context, agentID string) (bool, error) {
		_, err := h.Queries.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: parseUUID(agentID), WorkspaceID: parseUUID(workspaceID)})
		if err != nil && err != pgx.ErrNoRows {
			return false, err
		}
		return err == nil, nil
	}
	// M-542: Role-knowledge containment for null-workspace expert-home
	// records. A Role in this workspace owns its knowledge here; anything
	// else keeps the legacy allowance (see moctapi lookup).
	identity.RoleInWorkspace = func(ctx context.Context, agentID string) (bool, error) {
		row, err := h.Queries.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: parseUUID(agentID), WorkspaceID: parseUUID(workspaceID)})
		if err != nil {
			if err == pgx.ErrNoRows {
				return false, nil
			}
			return false, err
		}
		return row.Subtype == "role", nil
	}
	rest := r.URL.Path
	prefix := "/api/workspaces/" + workspaceID + "/moct"
	if len(rest) >= len(prefix) {
		rest = rest[len(prefix):]
	}
	moctapi.New(os.Getenv("MOCT_BASE_URL")).WithAllowedOrigins(moctAllowedOrigins()).WithHumanTokens(moctHumanTokens()).Serve(w, r, identity, rest)
}

// moctAllowedOrigins mirrors allowedOrigins in cmd/server (CORS_ALLOWED_ORIGINS
// first, then FRONTEND_ORIGIN, then the localhost dev defaults). The web app
// reaches this proxy through a Next.js rewrite, so the browser Origin (the
// public frontend host) never matches r.Host (the rewrite target); without the
// configured origins the moctapi origin gate rejects every web request with
// 403 (M-822). Keep in sync with cmd/server's resolution if it changes.
func moctAllowedOrigins() []string {
	raw := strings.TrimSpace(os.Getenv("CORS_ALLOWED_ORIGINS"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("FRONTEND_ORIGIN"))
	}
	if raw == "" {
		return []string{"http://localhost:3000", "http://localhost:5173", "http://localhost:5174"}
	}
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		if origin := strings.TrimSpace(part); origin != "" {
			origins = append(origins, origin)
		}
	}
	if len(origins) == 0 {
		return []string{"http://localhost:3000", "http://localhost:5173", "http://localhost:5174"}
	}
	return origins
}

// isMoctRecordVerbRequest reports whether r targets POST
// /team/v1/memory/{id}/{verb} for one of the human-only record verbs. The
// match mirrors moctapi.match so the human-only gate cannot drift from the
// route it guards.
func isMoctRecordVerbRequest(r *http.Request, verb string) bool {
	if r.Method != http.MethodPost {
		return false
	}
	segments := splitMoctPath(r.URL.Path)
	for i := 0; i+4 < len(segments); i++ {
		if segments[i] == "team" && segments[i+1] == "v1" && segments[i+2] == "memory" && segments[i+4] == verb {
			id := segments[i+3]
			if len(id) >= 1 && len(id) <= 64 {
				ok := true
				for _, c := range id {
					if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
						ok = false
						break
					}
				}
				if ok {
					return true
				}
			}
		}
	}
	return false
}

// isMoctPurgeRequest reports whether r targets the memory purge route.
func isMoctPurgeRequest(r *http.Request) bool {
	return isMoctRecordVerbRequest(r, "purge")
}

// isMoctApproveRequest reports whether r targets the memory approve route.
func isMoctApproveRequest(r *http.Request) bool {
	return isMoctRecordVerbRequest(r, "approve")
}

// isMoctRetractRequest reports whether r targets the memory retract route.
func isMoctRetractRequest(r *http.Request) bool {
	return isMoctRecordVerbRequest(r, "retract")
}

// isMoctCreateRequest reports whether r targets the memory create route. The
// match mirrors moctapi.match so the human-only gate cannot drift from the
// route it guards.
func isMoctCreateRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	segments := splitMoctPath(r.URL.Path)
	for i := 0; i+2 < len(segments); i++ {
		if segments[i] == "team" && segments[i+1] == "v1" && segments[i+2] == "memory" && i+3 == len(segments) {
			return true
		}
	}
	return false
}

// isMoctHeartbeatRequest reports whether r targets the presence heartbeat route.
// The match mirrors moctapi.match so the human-only gate cannot drift from the
// route it guards.
func isMoctHeartbeatRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	segments := splitMoctPath(r.URL.Path)
	for i := 0; i+3 < len(segments); i++ {
		if segments[i] == "team" && segments[i+1] == "v1" && segments[i+2] == "presence" && segments[i+3] == "heartbeat" {
			return true
		}
	}
	return false
}

// isMoctHumanWriteRequest reports whether r targets one of the five MOCT human
// write routes (M-1167). Read routes — including POST /memory/get — stay open.
func isMoctHumanWriteRequest(r *http.Request) bool {
	return isMoctCreateRequest(r) || isMoctApproveRequest(r) || isMoctRetractRequest(r) || isMoctPurgeRequest(r) || isMoctHeartbeatRequest(r)
}

func splitMoctPath(p string) []string {
	raw := strings.Split(strings.Trim(p, "/"), "/")
	out := raw[:0]
	for _, s := range raw {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// GetTaskMemoryReport returns the persisted memory part of a run's initial
// context report. The enclosing issue lookup applies the same privacy checks
// as the issue's run history before the task row is read.
func (h *Handler) GetTaskMemoryReport(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	workspaceID := uuidToString(issue.WorkspaceID)
	task, err := h.Queries.GetAgentTaskInWorkspace(r.Context(), db.GetAgentTaskInWorkspaceParams{ID: parseUUID(chi.URLParam(r, "taskId")), WorkspaceID: issue.WorkspaceID})
	if err != nil || task.IssueID != issue.ID {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	memory := memoryReportPart(task.Result)
	// M-578 (M-132 E3 revalidation): on dsh-sunk runs the daemon reports only
	// `question` rows, so the row transcript carries no tool calls — the run's
	// own session store is the transcript. Read it the same way the run
	// dialog does and translate to tool rows before extracting memory calls;
	// a failed read stays unavailable, never "no calls".
	tools := memoryToolsReport{Available: false, Calls: []memoryToolCall{}}
	rows, rowsErr := h.Queries.ListTaskMessages(r.Context(), task.ID)
	if h.dshTranscriptExternal() && !hasTranscriptRows(rows) {
		workDir := ""
		if task.WorkDir.Valid {
			workDir = strings.TrimSpace(task.WorkDir.String)
		}
		if events, err := h.readDshEvents(r.Context(), task.SessionID.String, workDir); err == nil {
			tools = memoryToolsReport{Available: true, Calls: memoryToolCalls(dshEntriesToTaskMessages(dshsession.Translate(events)))}
		}
	}
	if !tools.Available && rowsErr == nil {
		tools = memoryToolsReport{Available: true, Calls: memoryToolCalls(rows)}
	}
	writeJSON(w, http.StatusOK, struct {
		TaskID      string            `json:"task_id"`
		WorkspaceID string            `json:"workspace_id"`
		Memory      json.RawMessage   `json:"memory"`
		MemoryTools memoryToolsReport `json:"memory_tools"`
		// M-616: which block the run's reader found more useful, when they said.
		// Absent (null) on every run nobody has judged.
		Mark *MemoryMarkResponse `json:"mark"`
	}{TaskID: uuidToString(task.ID), WorkspaceID: workspaceID, Memory: memory, MemoryTools: tools,
		Mark: h.taskMemoryMark(r, task.ID, issue.WorkspaceID)})
}

func memoryReportPart(result json.RawMessage) json.RawMessage {
	var completed map[string]json.RawMessage
	if len(result) == 0 || json.Unmarshal(result, &completed) != nil {
		return json.RawMessage("null")
	}
	var report struct {
		Parts []json.RawMessage `json:"parts"`
	}
	if raw := completed["init_context"]; len(raw) == 0 || json.Unmarshal(raw, &report) != nil {
		return json.RawMessage("null")
	}
	for _, part := range report.Parts {
		var header struct {
			Part string `json:"part"`
		}
		if json.Unmarshal(part, &header) == nil && header.Part == "memory" {
			return part
		}
	}
	return json.RawMessage("null")
}
