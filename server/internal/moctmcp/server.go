// Package moctmcp is the `multica moct-mcp` stdio MCP server: the on-demand
// half of the MOCT seam (docs/moct-seam.md out-path 2, M-101).
//
// It exposes three tools — memory_search, memory_get, memory_note — as thin
// wrappers over server/internal/moct, the package that owns every HTTP call to
// moct-be. moct-be stays the only writer to the memory store; this server holds
// no state, no handle and no cache.
//
// Scope is passed as ENVIRONMENT, never as tool arguments (MOCT_WORKSPACE_ID,
// MOCT_EXPERT_ID, MOCT_TASK_REF, MOCT_CHANNEL_REF). A run therefore cannot
// express a request outside its own workspace, agent profile and issue — the
// tool schemas do not even carry those fields.
//
// Failure rule, inherited from the seam: a moct-be that is down, slow or
// answering 4xx/5xx produces a TOOL error the agent reads and works around,
// never a protocol error and never a non-zero exit. The daemon starts this
// server from inside a task, and an ACP/dsh runtime fails the whole session
// when a stdio MCP server dies (server/pkg/agent/acp_session.go) — so dying is
// exactly the behaviour that would make memory block a task.
package moctmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/multica-ai/multica/server/internal/moct"
)

const (
	// ProtocolVersion is the MCP revision this server speaks, matching the
	// version Multica's own MCP servers already answer with.
	ProtocolVersion = "2024-11-05"
	// ServerName is the name initialize reports; the daemon mounts this server
	// under the same name in the task's MCP config.
	ServerName = "moct"
	// ServerVersion identifies this server's tool surface to a connected
	// client; bumped by hand when a tool's shape changes.
	ServerVersion = "1"
	// maxRequestBytes caps one JSON-RPC frame. A memory_note body is the only
	// legitimately large input, and the client's own response cap is 1 MiB, so
	// this bounds a runaway the same way.
	maxRequestBytes = 1 << 20
	// callTimeout bounds one tool call, matching the inject path's budget plus
	// room for a write that has to wait on moct-be's duplicate check.
	callTimeout = 60 * time.Second
)

// Scope is the env-derived identity every tool call operates inside. All four
// values are D2 refs (multica:ws:…, multica:agent:…, multica:issue:…,
// multica:project:…); WorkspaceRef and ExpertRef are required by moct-be, the
// other two are optional buckets.
type Scope struct {
	WorkspaceRef string
	ExpertRef    string
	// ReadExpertRef, when set, is the knowledge profile reads are widened to
	// (an implementing Agent may read its Role's memory). Writes always stay
	// attributed to ExpertRef and may never target another expert's home.
	// Empty means the legacy single-expert seam — no behaviour change.
	ReadExpertRef string
	TaskRef       string
	ChannelRef    string
}

// Complete reports whether this scope can make any call at all. moct-be answers
// 400 to a read without workspaceId/expertId, so an incomplete scope is a
// configuration problem surfaced as a tool error rather than a crash loop.
func (s Scope) Complete() bool {
	return s.WorkspaceRef != "" && s.ExpertRef != ""
}

// readerScope widens the scope refs into the OR-ed tag filter every read takes.
func (s Scope) readerScope() moct.Scope {
	readExpert := s.ExpertRef
	if s.ReadExpertRef != "" {
		readExpert = s.ReadExpertRef
	}
	scope := moct.Scope{WorkspaceID: s.WorkspaceRef, ExpertID: readExpert}
	if s.ChannelRef != "" {
		scope.Channels = []string{s.ChannelRef}
	}
	if s.TaskRef != "" {
		scope.Tasks = []string{s.TaskRef}
	}
	return scope
}

// Server serves the three memory tools over stdio. A nil client is legal and
// makes every call fail as a tool error — that is the "moct-be is not
// configured/reachable on this host" shape, and it keeps the process alive.
type Server struct {
	client *moct.Client
	scope  Scope
	logger *slog.Logger
}

// New builds a server. client may be nil; scope may be incomplete. Both are
// reported per call rather than at construction, because a server that exits
// at startup takes the surrounding session with it.
func New(client *moct.Client, scope Scope, logger *slog.Logger) *Server {
	return &Server{client: client, scope: scope, logger: logger}
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Run serves newline-delimited JSON-RPC frames on in until it reaches EOF,
// writing every frame to out. One request is handled at a time, so out needs
// no lock: the loop never writes a second frame before the first is done.
func (s *Server) Run(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), maxRequestBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			// No id to echo: the frame gave us nothing to answer with.
			if err := writeFrame(out, response{JSONRPC: "2.0", ID: json.RawMessage("null"),
				Error: &rpcError{Code: -32700, Message: "request is not valid JSON-RPC"}}); err != nil {
				return err
			}
			continue
		}
		// A notification (no id) takes no reply, including for methods we do
		// not implement — that is the JSON-RPC rule, not a silent failure.
		if len(req.ID) == 0 {
			continue
		}
		result, rpcErr := s.handle(ctx, req)
		if result == nil && rpcErr == nil {
			continue
		}
		if err := writeFrame(out, response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr}); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func writeFrame(out io.Writer, frame response) error {
	encoded, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("moct-mcp: encode response: %w", err)
	}
	if _, err := out.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("moct-mcp: write response: %w", err)
	}
	return nil
}

func (s *Server) handle(ctx context.Context, req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": ServerName, "version": ServerVersion},
		}, nil
	case "notifications/initialized", "notifications/cancelled":
		// Answered by the id check in Run; listed so the method is not
		// reported as unsupported if a client sends it with an id anyway.
		return nil, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": toolDescriptors()}, nil
	case "tools/call":
		return s.callTool(ctx, req.Params)
	default:
		return nil, &rpcError{Code: -32601, Message: "unsupported method " + req.Method}
	}
}

func (s *Server) callTool(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil {
		return nil, &rpcError{Code: -32602, Message: "invalid tool call parameters"}
	}
	args := call.Arguments
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	var (
		payload any
		err     error
	)
	switch call.Name {
	case "memory_search":
		payload, err = s.search(ctx, args)
	case "memory_get":
		payload, err = s.get(ctx, args)
	case "memory_note":
		payload, err = s.note(ctx, args)
	case "memory_approve":
		payload, err = s.approve(ctx, args)
	case "memory_reject":
		payload, err = s.reject(ctx, args)
	case "memory_retract":
		payload, err = s.retractDirect(ctx, args)
	case "memory_update":
		payload, err = s.update(ctx, args)
	case "context_preview":
		payload, err = s.contextPreview(ctx, args)
	case "memory_stats":
		payload, err = s.stats(ctx, args)
	case "owner_presence":
		payload, err = s.ownerPresence(ctx, args)
	default:
		return nil, &rpcError{Code: -32602, Message: "unknown tool " + call.Name}
	}
	if err != nil {
		if s.logger != nil {
			s.logger.Info("moct-mcp: tool call failed", "tool", call.Name, "error", err)
		}
		return toolError(err), nil
	}
	text, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return toolError(marshalErr), nil
	}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": string(text)}}}, nil
}

// toolError renders a failure as a tool RESULT. The agent reads it, sees the
// call did not work, and carries on with the issue — which is the whole point
// of the seam's failure mode.
func toolError(err error) map[string]any {
	return map[string]any{
		"isError": true,
		"content": []map[string]any{{"type": "text", "text": hintAuthRefusal(err).Error()}},
	}
}

// hintAuthRefusal appends an actionable hint to a moct-be 401 (M-1167): the
// write had no or an invalid team credential, which is a provisioning problem
// the agent cannot fix by retrying, while reads keep working.
func hintAuthRefusal(err error) error {
	var apiErr *moct.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	if apiErr.StatusCode == http.StatusUnauthorized || apiErr.Code == "UNAUTHORIZED" {
		return fmt.Errorf("%w (moct-be refused this request: missing or invalid team credential; MOCT_TEAM_TOKEN is not provisioned for this agent. Memory reads still work.)", err)
	}
	return err
}

// notConfigured is the per-call failure for a server started without a usable
// client or scope. It is an error and not an exit for the reason in the package
// doc: this process must outlive its own misconfiguration.
func (s *Server) notConfigured() error {
	if s.client == nil {
		return errors.New("moct memory is not configured on this host: no moct-be base URL")
	}
	if !s.scope.Complete() {
		return errors.New("moct memory is not configured for this run: workspace and expert refs are required")
	}
	return nil
}

func (s *Server) search(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		Query  string   `json:"q"`
		Types  []string `json:"types"`
		Homes  []string `json:"homes"`
		Status string   `json:"status"`
		Limit  int      `json:"limit"`
		Cursor string   `json:"cursor"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("memory_search: bad arguments: %w", err)
	}
	return s.client.Search(ctx, moct.SearchParams{
		Scope:  s.scope.readerScope(),
		Query:  in.Query,
		Types:  in.Types,
		Homes:  in.Homes,
		Status: in.Status,
		Limit:  in.Limit,
		Cursor: in.Cursor,
	})
}

func (s *Server) get(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("memory_get: bad arguments: %w", err)
	}
	// The client enforces 1..10 ids; its error reads as a tool error and the
	// agent retries with a legal batch. Ids outside this scope come back in
	// GetResult.Missing, never as data.
	return s.client.Get(ctx, in.IDs, s.scope.readerScope())
}

func (s *Server) note(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		Type              string         `json:"type"`
		Title             string         `json:"title"`
		Body              string         `json:"body"`
		Attrs             map[string]any `json:"attrs"`
		Home              *moct.Home     `json:"home"`
		ConfirmNew        bool           `json:"confirmNew"`
		Supersedes        *string        `json:"supersedes"`
		SupersedesVersion *int           `json:"supersedesVersion"`
		Retract           *string        `json:"retract"`
		RetractVersion    *int           `json:"retractVersion"`
		RetractReason     *string        `json:"retractReason"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("memory_note: bad arguments: %w", err)
	}
	// Retract is a second verb on this tool so an agent needs no new tool to
	// withdraw its own record. It runs instead of a note (a withdrawal
	// writes no replacement); supersede-then-write stays on memory_note's
	// supersedes path. moct-be enforces authorship: retracting or
	// superseding a record the run did not author is NOT_OWNER there.
	if in.Retract != nil {
		if *in.Retract == "" {
			return nil, errors.New("memory_note: retract needs the record id to withdraw")
		}
		baseVersion := 0
		if in.RetractVersion != nil {
			baseVersion = *in.RetractVersion
		}
		reason := ""
		if in.RetractReason != nil {
			reason = *in.RetractReason
		}
		return s.client.Retract(ctx, moct.RetractParams{
			ID:          *in.Retract,
			BaseVersion: baseVersion,
			Reason:      reason,
			WorkspaceID: s.scope.WorkspaceRef,
			Actor:       moct.Actor{Kind: "member", ID: s.scope.ExpertRef},
		})
	}
	home, err := s.noteHome(in.Home)
	if err != nil {
		return nil, err
	}
	out, err := s.client.Note(ctx, moct.NoteParams{
		Type:  in.Type,
		Title: in.Title,
		Body:  in.Body,
		Attrs: in.Attrs,
		Home:  home,
		// From env, never from arguments: the record is written into this
		// run's workspace and attributed to this run's knowledge profile.
		WorkspaceID: s.scope.WorkspaceRef,
		Actor:       moct.Actor{Kind: "member", ID: s.scope.ExpertRef},
		ConfirmNew:  in.ConfirmNew,
		// Top-level on the wire: moct-be reads body.supersedes, while
		// attrs.supersedes is refused as an unknown key (M-605). Callers
		// sending the old attrs shape get it promoted, not a 400.
		Supersedes:        promotedSupersedes(in.Supersedes, in.Attrs),
		SupersedesVersion: in.SupersedesVersion,
	})
	if err != nil {
		return nil, hintScopeRefusal(err)
	}
	return out, nil
}

// ownerPresence fetches the workspace Owner's online/offline state from the
// presence endpoint. It is read-only, has no arguments (the workspace ref comes
// from the env-derived scope), and fails as a tool error when moct-be is down.
func (s *Server) ownerPresence(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	presence, err := s.client.Presence(ctx, s.scope.WorkspaceRef)
	if err != nil {
		return nil, fmt.Errorf("owner_presence: %w", err)
	}
	return map[string]any{
		"ownerOnline": presence.OwnerOnline(),
		"state":       presence.State,
		"lastBeat":    presence.LastBeatAt,
		"since":       presence.Since,
		"surfaces":    presence.Surfaces,
	}, nil
}

// hintScopeRefusal appends the accepted ref format to a moct-be scope
// refusal, so the next attempt names a ref moct-be accepts (M-605/3). The
// M-600 run burned four attempts on bare `moct` / `workspace` / uuid refs
// because SCOPE_FORBIDDEN never said what a team home ref looks like.
func hintScopeRefusal(err error) error {
	var apiErr *moct.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "SCOPE_FORBIDDEN" {
		return err
	}
	return fmt.Errorf("%w (team home ref is {\"kind\":\"team\", \"ref\":\"multica:ws:<workspace uuid>\"}; task/channel/expert homes take multica:issue:<uuid>, multica:project:<uuid>, multica:agent:<uuid>)", err)
}

// promotedSupersedes moves a supersedes id sent in the old attrs shape to the
// top-level field moct-be actually reads. moct-be's attrs are an allow-list
// per type, so attrs.supersedes never survived validation — it 400'd. The key
// is dropped from Attrs (keeping it would 400); the returned id is what note
// sends top-level.
func promotedSupersedes(explicit *string, attrs map[string]any) *string {
	if explicit != nil {
		return explicit
	}
	if attrs == nil {
		return nil
	}
	raw, ok := attrs["supersedes"]
	if !ok {
		return nil
	}
	// Drop the legacy key unconditionally: moct-be allow-lists attrs per
	// type, so a surviving attrs.supersedes would 400 the write. Only a
	// non-empty string id promotes to the top-level field.
	delete(attrs, "supersedes")
	id, ok := raw.(string)
	if !ok || id == "" {
		return nil
	}
	return &id
}

// noteHome is the write's home: the caller's, the run's task home, or — when
// the run names no explicit home and is not attached to an issue — the team
// home (M-605). The team home is the only workspace-wide home a run's own
// refs can always name: {kind:"team", ref:<workspace ref>}. That keeps a
// convention/decision writable from any run instead of failing with "pass
// home explicitly".
func (s *Server) noteHome(explicit *moct.Home) (moct.Home, error) {
	if explicit != nil {
		if explicit.Ref == "" {
			// {kind:"team"} without a ref fills in this run's workspace
			// (M-605): the failing shape from the M-600 run that passed
			// bare "team"/"workspace"/"moct" refs and got SCOPE_FORBIDDEN.
			if explicit.Kind == "team" {
				return moct.Home{Kind: "team", Ref: s.scope.WorkspaceRef}, nil
			}
			return moct.Home{}, errors.New("memory_note: home needs both kind and ref; for a team-wide record use {\"kind\":\"team\"} and this run's workspace is filled in")
		}
		if explicit.Kind == "" {
			return moct.Home{}, errors.New("memory_note: home needs both kind and ref; for a team-wide record use {\"kind\":\"team\"} and this run's workspace is filled in")
		}
		// In dual-scope mode an Agent may read its Role's memory but must
		// never write into that scope: an expert home outside this run's own
		// knowledge profile is refused before any request reaches moct-be.
		if s.scope.ReadExpertRef != "" && explicit.Kind == "expert" && explicit.Ref != s.scope.ExpertRef {
			return moct.Home{}, errors.New("memory_note: a run may only write to its own expert scope")
		}
		return *explicit, nil
	}
	if s.scope.TaskRef == "" {
		return moct.Home{Kind: "team", Ref: s.scope.WorkspaceRef}, nil
	}
	return moct.Home{Kind: "task", Ref: s.scope.TaskRef}, nil
}

// approve handles memory_approve (batch, with dry_run).
func (s *Server) approve(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		IDs          []string `json:"ids"`
		BaseVersions []int    `json:"baseVersions"`
		Reason       string   `json:"reason"`
		DryRun       bool     `json:"dry_run"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("memory_approve: bad arguments: %w", err)
	}
	if len(in.IDs) == 0 || len(in.IDs) != len(in.BaseVersions) {
		return nil, errors.New("memory_approve: ids and baseVersions must be non-empty and the same length")
	}
	type result struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Record any    `json:"record,omitempty"`
		Error  string `json:"error,omitempty"`
	}
	out := make([]result, 0, len(in.IDs))
	for i, id := range in.IDs {
		if in.DryRun {
			rec, err := s.client.Get(ctx, []string{id}, s.scope.readerScope())
			if err != nil {
				out = append(out, result{ID: id, Status: "dry_run", Error: err.Error()})
				continue
			}
			var r any
			if len(rec.Records) > 0 {
				r = rec.Records[0]
			} else {
				r = rec.Missing
			}
			out = append(out, result{ID: id, Status: "dry_run", Record: r})
			continue
		}
		rec, err := s.client.Approve(ctx, moct.ApproveParams{
			ID:          id,
			BaseVersion: in.BaseVersions[i],
			Reason:      in.Reason,
			WorkspaceID: s.scope.WorkspaceRef,
			Actor:       moct.Actor{Kind: "member", ID: s.scope.ExpertRef},
		})
		if err != nil {
			out = append(out, result{ID: id, Status: "error", Error: err.Error()})
			continue
		}
		out = append(out, result{ID: id, Status: "approved", Record: rec})
	}
	return map[string]any{"results": out}, nil
}

// reject handles memory_reject (batch, with dry_run).
func (s *Server) reject(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		IDs          []string `json:"ids"`
		BaseVersions []int    `json:"baseVersions"`
		Reason       string   `json:"reason"`
		DryRun       bool     `json:"dry_run"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("memory_reject: bad arguments: %w", err)
	}
	if len(in.IDs) == 0 || len(in.IDs) != len(in.BaseVersions) {
		return nil, errors.New("memory_reject: ids and baseVersions must be non-empty and the same length")
	}
	type result struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Record any    `json:"record,omitempty"`
		Error  string `json:"error,omitempty"`
	}
	out := make([]result, 0, len(in.IDs))
	for i, id := range in.IDs {
		if in.DryRun {
			rec, err := s.client.Get(ctx, []string{id}, s.scope.readerScope())
			if err != nil {
				out = append(out, result{ID: id, Status: "dry_run", Error: err.Error()})
				continue
			}
			var r any
			if len(rec.Records) > 0 {
				r = rec.Records[0]
			} else {
				r = rec.Missing
			}
			out = append(out, result{ID: id, Status: "dry_run", Record: r})
			continue
		}
		// memory_reject only applies to pending records: retract would also
		// accept active ones and withdraw live memory.
		got, err := s.client.Get(ctx, []string{id}, s.scope.readerScope())
		if err != nil {
			out = append(out, result{ID: id, Status: "error", Error: err.Error()})
			continue
		}
		if len(got.Records) == 0 {
			out = append(out, result{ID: id, Status: "error", Error: "record not found"})
			continue
		}
		if got.Records[0].Status != "pending" {
			out = append(out, result{ID: id, Status: "error", Error: "memory_reject: record is not pending (status=" + got.Records[0].Status + ")"})
			continue
		}
		rec, err := s.client.Retract(ctx, moct.RetractParams{
			ID:          id,
			BaseVersion: in.BaseVersions[i],
			Reason:      in.Reason,
			WorkspaceID: s.scope.WorkspaceRef,
			Actor:       moct.Actor{Kind: "member", ID: s.scope.ExpertRef},
		})
		if err != nil {
			out = append(out, result{ID: id, Status: "error", Error: err.Error()})
			continue
		}
		out = append(out, result{ID: id, Status: "rejected", Record: rec})
	}
	return map[string]any{"results": out}, nil
}

// retractDirect handles memory_retract (single, with dry_run).
func (s *Server) retractDirect(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		ID          string `json:"id"`
		BaseVersion int    `json:"baseVersion"`
		Reason      string `json:"reason"`
		DryRun      bool   `json:"dry_run"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("memory_retract: bad arguments: %w", err)
	}
	if in.ID == "" {
		return nil, errors.New("memory_retract: id is required")
	}
	if in.DryRun {
		rec, err := s.client.Get(ctx, []string{in.ID}, s.scope.readerScope())
		if err != nil {
			return nil, err
		}
		if len(rec.Records) == 0 {
			return map[string]any{"status": "dry_run", "missing": rec.Missing}, nil
		}
		return map[string]any{"status": "dry_run", "record": rec.Records[0]}, nil
	}
	rec, err := s.client.Retract(ctx, moct.RetractParams{
		ID:          in.ID,
		BaseVersion: in.BaseVersion,
		Reason:      in.Reason,
		WorkspaceID: s.scope.WorkspaceRef,
		Actor:       moct.Actor{Kind: "member", ID: s.scope.ExpertRef},
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// update handles memory_update (single, with dry_run).
func (s *Server) update(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		ID          string         `json:"id"`
		BaseVersion int            `json:"baseVersion"`
		Title       *string        `json:"title"`
		Body        *string        `json:"body"`
		Attrs       map[string]any `json:"attrs"`
		HasAttrs    bool           `json:"-"`
		Pinned      *bool          `json:"pinned"`
		Priority    *int           `json:"priority"`
		Reason      string         `json:"reason"`
		DryRun      bool           `json:"dry_run"`

		ConflictsWith *[]string `json:"conflictsWith"`
	}
	// detect attrs presence
	raw := map[string]json.RawMessage{}
	_ = json.Unmarshal(args, &raw)
	_, in.HasAttrs = raw["attrs"]
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("memory_update: bad arguments: %w", err)
	}
	if in.ID == "" {
		return nil, errors.New("memory_update: id is required")
	}
	if in.DryRun {
		rec, err := s.client.Get(ctx, []string{in.ID}, s.scope.readerScope())
		if err != nil {
			return nil, err
		}
		if len(rec.Records) == 0 {
			return map[string]any{"status": "dry_run", "missing": rec.Missing}, nil
		}
		return map[string]any{"status": "dry_run", "record": rec.Records[0]}, nil
	}
	pp := moct.PatchParams{
		ID:          in.ID,
		BaseVersion: in.BaseVersion,
		Reason:      in.Reason,
		WorkspaceID: s.scope.WorkspaceRef,
		Actor:       moct.Actor{Kind: "member", ID: s.scope.ExpertRef},
	}
	if in.Title != nil {
		pp.Title = in.Title
		pp.HasTitle = true
	}
	if in.Body != nil {
		pp.Body = in.Body
		pp.HasBody = true
	}
	if in.HasAttrs {
		pp.Attrs = in.Attrs
		pp.HasAttrs = true
	}
	if in.Pinned != nil {
		pp.Pinned = in.Pinned
		pp.HasPinned = true
	}
	if in.Priority != nil {
		pp.Priority = in.Priority
		pp.HasPriority = true
	}
	if in.ConflictsWith != nil {
		pp.ConflictsWith = *in.ConflictsWith
		pp.HasConflictsWith = true
	}
	rec, err := s.client.Patch(ctx, pp)
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// stats handles memory_stats (aggregation over search, status=all).
func (s *Server) stats(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		Limit int `json:"limit"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("memory_stats: bad arguments: %w", err)
	}
	if in.Limit <= 0 || in.Limit > 20 {
		in.Limit = 20
	}
	byStatus := map[string]int{}
	byType := map[string]int{}
	byHome := map[string]int{}
	tokensByStatus := map[string]int{}
	total := 0
	cursor := ""
	for {
		sr, err := s.client.Search(ctx, moct.SearchParams{
			Scope:  s.scope.readerScope(),
			Status: "all",
			Limit:  in.Limit,
			Cursor: cursor,
		})
		if err != nil {
			return nil, err
		}
		for _, r := range sr.Results {
			byStatus[r.Status]++
			byType[r.Type]++
			byHome[r.Home.Kind]++
			tokensByStatus[r.Status] += r.Tokens
			total++
		}
		if sr.NextCursor == "" {
			break
		}
		cursor = sr.NextCursor
	}
	return map[string]any{
		"total":            total,
		"by_status":        byStatus,
		"by_type":          byType,
		"by_home":          byHome,
		"tokens_by_status": tokensByStatus,
	}, nil
}

// contextPreview handles context_preview (read-only Inject preview).
func (s *Server) contextPreview(ctx context.Context, args json.RawMessage) (any, error) {
	if err := s.notConfigured(); err != nil {
		return nil, err
	}
	var in struct {
		LayerTokens int `json:"layerTokens"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("context_preview: bad arguments: %w", err)
	}
	inj, err := s.client.Inject(ctx, moct.InjectParams{
		WorkspaceID: s.scope.WorkspaceRef,
		ExpertID:    s.scope.ExpertRef,
		TaskRef:     s.scope.TaskRef,
		ChannelRef:  s.scope.ChannelRef,
		LayerTokens: in.LayerTokens,
	})
	if err != nil {
		return nil, err
	}
	if in.LayerTokens > 0 && inj != nil && inj.Tokens > in.LayerTokens {
		capInjectionToBudget(inj, in.LayerTokens)
	}
	return inj, nil
}

// capInjectionToBudget defensively enforces inj.Tokens <= budget when a backend
// returns more tokens than requested, deferring overflow entries into Omitted
// and Index so callers never see an over-budget preview.
func capInjectionToBudget(inj *moct.Injection, budget int) {
	if inj == nil || budget <= 0 || inj.Tokens <= budget {
		return
	}
	kept := make([]moct.Entry, 0, len(inj.Entries))
	used := 0
	for _, entry := range inj.Entries {
		if used+entry.Tokens > budget {
			inj.Omitted++
			appendDeferredToIndex(inj, entry)
			continue
		}
		kept = append(kept, entry)
		used += entry.Tokens
	}
	inj.Entries = kept
	inj.Tokens = used
}

func appendDeferredToIndex(inj *moct.Injection, entry moct.Entry) {
	item := moct.IndexItem{
		ID:     entry.ID,
		Type:   entry.Type,
		Title:  entry.Title,
		Tokens: entry.Tokens,
		Pinned: entry.Pinned,
	}
	for i := range inj.Index {
		if inj.Index[i].Home == entry.Home {
			inj.Index[i].More++
			if len(inj.Index[i].Items) < 5 {
				inj.Index[i].Items = append(inj.Index[i].Items, item)
			}
			return
		}
	}
	inj.Index = append(inj.Index, moct.IndexLayer{
		Home:  entry.Home,
		More:  1,
		Items: []moct.IndexItem{item},
	})
}
