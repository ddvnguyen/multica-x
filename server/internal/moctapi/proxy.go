// Package moctapi implements the authenticated, workspace-scoped HTTP seam
// from multica-be to moct-be. moct-be trusts caller supplied scope, so this
// package constructs those values from the authenticated server identity.
package moctapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxBody = 64 << 10
	maxPage = 20
)

var (
	recordID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	uuid     = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// Identity is derived by multica-be after workspace membership is checked.
type Identity struct {
	WorkspaceID      string
	ActorID          string
	Admin            bool
	IsOwner          bool
	AgentInWorkspace func(context.Context, string) (bool, error)
	// RoleInWorkspace reports whether an agent id names a Role in this
	// workspace (M-542). Used only to contain null-workspace Role knowledge:
	// nil keeps the legacy allowance everywhere.
	RoleInWorkspace func(context.Context, string) (bool, error)
	// Machine is true when the caller authenticated with a machine credential
	// (task token, MCP token, agent token) rather than a person's session
	// (M-1167). A machine identity never receives a human bearer credential,
	// even when the machine acts on behalf of a human owner.
	Machine bool
}

type Proxy struct {
	baseURL        string
	client         *http.Client
	allowedOrigins []string
	humanTokens    map[string]string
}

func New(baseURL string) *Proxy {
	return &Proxy{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// WithAllowedOrigins lets the server side declare the frontend origins whose
// browser requests are trusted (CORS_ALLOWED_ORIGINS / FRONTEND_ORIGIN). The
// web app reaches this proxy through a Next.js rewrite, so the Origin header
// carries the public frontend host while r.Host carries the rewrite target
// host; the two never match and the exact-match gate rejected every web
// heartbeat with 403 (M-822). Configured origins are still exact host
// matches: subdomains and suffix lookalikes are not accepted.
func (p *Proxy) WithAllowedOrigins(origins []string) *Proxy {
	for _, raw := range origins {
		trimmed := strings.Trim(strings.TrimSpace(raw), "/")
		if trimmed == "" {
			continue
		}
		if u, err := url.Parse(trimmed); err == nil && u.Host != "" {
			trimmed = u.Host
		}
		if !containsFold(p.allowedOrigins, trimmed) {
			p.allowedOrigins = append(p.allowedOrigins, trimmed)
		}
	}
	return p
}

// WithHumanTokens registers the human credential each member ref
// ("multica:user:<uuid>") may present to moct-be for human write routes
// (M-1167). moct-be derives the actor from that bearer token; the proxy never
// forwards a token for reads, and an admin without an entry is refused before
// any upstream call. Empty/nil means no member is provisioned (writes 403).
func (p *Proxy) WithHumanTokens(tokens map[string]string) *Proxy {
	if len(tokens) == 0 {
		return p
	}
	if p.humanTokens == nil {
		p.humanTokens = make(map[string]string, len(tokens))
	}
	for ref, token := range tokens {
		if strings.TrimSpace(ref) != "" && strings.TrimSpace(token) != "" {
			p.humanTokens[ref] = strings.TrimSpace(token)
		}
	}
	return p
}

// humanWriteKind reports whether a route kind mutates state as the human and
// therefore needs the caller's human credential (M-1167). Reads — including
// the POST read routes list/get/usage/versions/presence_get — stay open.
func humanWriteKind(kind string) bool {
	switch kind {
	case "create", "approve", "retract", "purge", "presence_heartbeat":
		return true
	default:
		return false
	}
}

// originAllowed reports whether a request's Origin header may reach the
// proxy. An Origin whose host equals r.Host is the classic same-host case.
// Otherwise the Origin's host must exactly match one of the configured
// frontend origins. Empty or unparseable Origins are rejected.
func (p *Proxy) originAllowed(origin, requestHost string) bool {
	u, err := url.Parse(origin)
	if err != nil || requestHost == "" || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, requestHost) {
		return true
	}
	for _, allowed := range p.allowedOrigins {
		if strings.EqualFold(u.Host, allowed) {
			return true
		}
	}
	return false
}

func containsFold(list []string, value string) bool {
	for _, item := range list {
		if strings.EqualFold(item, value) {
			return true
		}
	}
	return false
}

// Serve routes one request. The caller must first authenticate the user and
// verify membership in Identity.WorkspaceID.
func (p *Proxy) Serve(w http.ResponseWriter, r *http.Request, identity Identity, rest string) {
	if identity.WorkspaceID == "" || identity.ActorID == "" {
		writeError(w, http.StatusForbidden, "workspace access denied")
		return
	}
	if p.baseURL == "" || !safeOrigin(p.baseURL) {
		writeError(w, http.StatusServiceUnavailable, "moct-be is not configured")
		return
	}
	path := "/" + strings.TrimLeft(rest, "/")
	route, status := match(r.Method, path)
	if status != 0 {
		writeError(w, status, map[int]string{http.StatusNotFound: "not found", http.StatusMethodNotAllowed: "method not allowed"}[status])
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && !p.originAllowed(origin, r.Host) {
		writeError(w, http.StatusForbidden, "cross-origin request")
		return
	}
	if r.Method == http.MethodPost && !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "content-type must be application/json")
		return
	}
	if route.kind == "status" {
		p.status(w, r)
		return
	}
	// M-1167: human write routes carry the caller's human bearer credential so
	// moct-be derives the actor from it. A machine credential is refused here
	// as well as in the handler, and an admin whose member has no provisioned
	// credential is refused before any upstream call (no existence oracle).
	humanToken := ""
	if humanWriteKind(route.kind) {
		if identity.Machine {
			writeError(w, http.StatusForbidden, "memory writes and owner presence heartbeats need a human member with owner or admin role")
			return
		}
		humanToken = p.humanTokens["multica:user:"+identity.ActorID]
		if humanToken == "" {
			writeError(w, http.StatusForbidden, "MOCT human credential is not provisioned for this member")
			return
		}
	}
	query := url.Values{}
	query.Set("workspaceId", "multica:ws:"+identity.WorkspaceID)
	query.Set("expertId", "multica:user:"+identity.ActorID)
	query.Set("all", "1")
	var target string
	var body []byte
	method := r.Method
	switch route.kind {
	case "list":
		for _, key := range []string{"q", "types", "homes", "status", "cursor"} {
			if value := r.URL.Query().Get(key); value != "" {
				query.Set(key, truncate(value, map[string]int{"cursor": 256, "q": 256, "types": 256, "homes": 256, "status": 256}[key]))
			}
		}
		if value := r.URL.Query().Get("limit"); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil {
				writeError(w, 400, "limit must be a whole number")
				return
			}
			if n < 1 {
				n = 1
			}
			if n > maxPage {
				n = maxPage
			}
			query.Set("limit", strconv.Itoa(n))
		}
		expert, ok := p.expert(r.Context(), identity, r.URL.Query().Get("expertAgentId"), w)
		if !ok {
			return
		}
		query.Set("expertId", expert)
		target = "/team/v1/memory?" + query.Encode()
	case "usage":
		target = "/team/v1/memory/usage?" + url.Values{"workspaceId": {"multica:ws:" + identity.WorkspaceID}}.Encode()
	case "get":
		data, err := readBody(r)
		if err != nil {
			writeError(w, err.status, err.message)
			return
		}
		var input struct {
			IDs []string `json:"ids"`
		}
		if json.Unmarshal(data, &input) != nil || len(input.IDs) < 1 || len(input.IDs) > 10 {
			writeError(w, 400, "ids must be 1..10 record ids")
			return
		}
		for _, id := range input.IDs {
			if !recordID.MatchString(id) {
				writeError(w, 400, "ids must be 1..10 record ids")
				return
			}
		}
		expert, ok := p.expert(r.Context(), identity, r.URL.Query().Get("expertAgentId"), w)
		if !ok {
			return
		}
		query.Set("expertId", expert)
		// Route human UI detail reads through MOCT's read-only GET /memory/:id
		// endpoint so browsing never increments use_count or resets last_used_at,
		// while preserving the {records, missing} response shape expected by the UI.
		p.lookupRecords(w, r.Context(), input.IDs, query)
		return
	case "create":
		if !identity.Admin {
			writeError(w, http.StatusForbidden, "adding a memory note needs a workspace owner or admin")
			return
		}
		data, err := readBody(r)
		if err != nil {
			writeError(w, err.status, err.message)
			return
		}
		var input struct {
			Type     string         `json:"type"`
			Title    string         `json:"title"`
			Body     string         `json:"body"`
			Attrs    map[string]any `json:"attrs,omitempty"`
			HomeKind string         `json:"homeKind"`
			HomeRef  string         `json:"homeRef"`
		}
		if json.Unmarshal(data, &input) != nil {
			writeError(w, 400, "title, body, type and home are required")
			return
		}
		noteType := strings.TrimSpace(input.Type)
		switch noteType {
		case "decision", "rule", "how_to_work":
		default:
			writeError(w, 400, "type must be decision, rule or how_to_work")
			return
		}
		if strings.TrimSpace(input.Title) == "" || strings.TrimSpace(input.Body) == "" {
			writeError(w, 400, "title, body, type and home are required")
			return
		}
		if len(input.Title) > 500 || len(input.Body) > 20000 {
			writeError(w, 400, "title must be at most 500 characters and body at most 20000")
			return
		}
		homeKind := strings.TrimSpace(input.HomeKind)
		homeRef := strings.TrimSpace(input.HomeRef)
		if homeKind == "" || homeRef == "" {
			if homeKind == "" && homeRef == "" {
				homeKind = "team"
				homeRef = "multica:ws:" + identity.WorkspaceID
			} else {
				writeError(w, 400, "title, body, type and home are required")
				return
			}
		}
		switch homeKind {
		case "team":
			if homeRef != "multica:ws:"+identity.WorkspaceID {
				writeError(w, http.StatusNotFound, "no such home in this workspace")
				return
			}
		case "task":
			issueID, ok := strings.CutPrefix(homeRef, "multica:issue:")
			if !ok || !uuid.MatchString(issueID) {
				writeError(w, 400, "task home must be a multica:issue ref")
				return
			}
			if noteType == "decision" {
				if input.Attrs == nil {
					writeError(w, 400, "a decision needs its decidedBy and sourceRef attributes")
					return
				}
				decidedBy, _ := input.Attrs["decidedBy"].(string)
				sourceRef, _ := input.Attrs["sourceRef"].(string)
				if strings.TrimSpace(decidedBy) == "" || strings.TrimSpace(sourceRef) == "" {
					writeError(w, 400, "a decision needs its decidedBy and sourceRef attributes")
					return
				}
			}
			if noteType != "decision" {
				writeError(w, 400, "an issue home takes a decision only")
				return
			}
		case "channel":
			projectID, ok := strings.CutPrefix(homeRef, "multica:project:")
			if !ok || !uuid.MatchString(projectID) {
				writeError(w, 400, "channel home must be a multica:project ref")
				return
			}
			if noteType != "decision" && noteType != "rule" && noteType != "how_to_work" {
				writeError(w, 400, "a project home takes a decision, rule or how_to_work")
				return
			}
			if noteType == "rule" && !validRuleLevel(input.Attrs) {
				writeError(w, 400, "a rule needs attrs.level must or should")
				return
			}
		default:
			writeError(w, 400, "homeKind must be team, task or channel")
			return
		}
		if homeKind == "team" {
			switch noteType {
			case "rule":
				if !validRuleLevel(input.Attrs) {
					writeError(w, 400, "a rule needs attrs.level must or should")
					return
				}
			case "how_to_work":
				writeError(w, 400, "how_to_work cannot live in the workspace home; file it on a project")
				return
			case "decision":
				writeError(w, 400, "a decision needs an issue home")
				return
			}
		}
		payload := map[string]any{
			"type":        noteType,
			"title":       strings.TrimSpace(input.Title),
			"body":        input.Body,
			"home":        map[string]string{"kind": homeKind, "ref": homeRef},
			"workspaceId": "multica:ws:" + identity.WorkspaceID,
			"actor":       map[string]string{"kind": "human", "id": "multica:user:" + identity.ActorID},
		}
		if len(input.Attrs) > 0 {
			payload["attrs"] = input.Attrs
		}
		body, _ = json.Marshal(payload)
		method = http.MethodPost
		target = "/team/v1/memory?" + query.Encode()
	case "versions", "approve", "retract", "purge":
		found, wsID, err := p.lookup(r.Context(), identity, route.id)
		if err != nil {
			writeError(w, http.StatusBadGateway, "memory lookup failed")
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, "no such memory record in this workspace")
			return
		}
		if route.kind != "versions" {
			if wsID == "" {
				writeError(w, http.StatusForbidden, "a record outside any workspace cannot be approved or retracted here")
				return
			}
			if wsID != "multica:ws:"+identity.WorkspaceID {
				writeError(w, http.StatusNotFound, "no such memory record in this workspace")
				return
			}
			if !identity.Admin {
				if route.kind == "purge" {
					writeError(w, http.StatusForbidden, "deleting memory needs a workspace owner or admin")
				} else {
					writeError(w, http.StatusForbidden, "approving memory needs a workspace owner or admin")
				}
				return
			}
			if route.kind == "purge" {
				body, _ = json.Marshal(map[string]any{"actor": map[string]string{"kind": "human", "id": "multica:user:" + identity.ActorID}})
			} else {
				data, err := readBody(r)
				if err != nil {
					writeError(w, err.status, err.message)
					return
				}
				var input struct {
					BaseVersion int    `json:"baseVersion"`
					Reason      string `json:"reason"`
				}
				if json.Unmarshal(data, &input) != nil || input.BaseVersion < 1 {
					writeError(w, 400, "baseVersion must be the version you were shown")
					return
				}
				if len(input.Reason) > 500 {
					writeError(w, 400, "reason must be a string of at most 500 characters")
					return
				}
				payload := map[string]any{"baseVersion": input.BaseVersion, "actor": map[string]string{"kind": "human", "id": "multica:user:" + identity.ActorID}}
				if strings.TrimSpace(input.Reason) != "" {
					payload["reason"] = strings.TrimSpace(input.Reason)
				}
				body, _ = json.Marshal(payload)
			}
		}
		method = http.MethodGet
		if route.kind != "versions" {
			method = http.MethodPost
		}
		// moct-be v9 (M-546) scopes single-record routes by workspace: the
		// relay carries the same scope the lookup gate just proved.
		q := url.Values{"workspaceId": {"multica:ws:" + identity.WorkspaceID}}
		target = "/team/v1/memory/" + url.PathEscape(route.id)
		if route.kind == "versions" {
			target += "/versions?" + q.Encode()
		} else {
			target += "/" + route.kind + "?" + q.Encode()
		}
	case "presence_heartbeat":
		// moct-be reads a JSON body, not query params. Client identity fields
		// (clientId, surface) come from the client; workspace, actor and
		// isOwner are stamped server-side from the authenticated member so a
		// client cannot spoof another actor or Owner status.
		data, err := readBody(r)
		if err != nil {
			writeError(w, err.status, err.message)
			return
		}
		var input struct {
			ClientID string `json:"clientId"`
			Surface  string `json:"surface"`
		}
		if json.Unmarshal(data, &input) != nil {
			writeError(w, 400, "body must be a JSON object with clientId and surface")
			return
		}
		if strings.TrimSpace(input.ClientID) == "" || len(input.ClientID) > 100 {
			writeError(w, 400, "clientId must be a string of 1..100 characters")
			return
		}
		if strings.TrimSpace(input.Surface) == "" || len(input.Surface) > 50 {
			writeError(w, 400, "surface must be a string of 1..50 characters")
			return
		}
		body, _ = json.Marshal(map[string]any{
			"workspaceId": "multica:ws:" + identity.WorkspaceID,
			"actorRef":    "multica:user:" + identity.ActorID,
			"clientId":    input.ClientID,
			"surface":     input.Surface,
			"isOwner":     identity.IsOwner,
		})
		target = "/team/v1/presence/heartbeat"
		method = http.MethodPost
	case "presence_get":
		q := url.Values{
			"workspaceId": {"multica:ws:" + identity.WorkspaceID},
		}
		target = "/team/v1/presence?" + q.Encode()
		method = http.MethodGet
	default:
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	p.relay(w, r, method, target, body, humanToken)
}

// validRuleLevel reports whether attrs carries the level moct-be requires on
// a rule: must or should, nothing else.
func validRuleLevel(attrs map[string]any) bool {
	if attrs == nil {
		return false
	}
	level, _ := attrs["level"].(string)
	return level == "must" || level == "should"
}

type matchedRoute struct{ kind, id string }

func match(method, path string) (matchedRoute, int) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	get := method == http.MethodGet
	post := method == http.MethodPost
	if len(parts) == 1 && parts[0] == "status" {
		if get {
			return matchedRoute{kind: "status"}, 0
		}
		return matchedRoute{}, 405
	}
	if len(parts) == 3 && parts[0] == "team" && parts[1] == "v1" && parts[2] == "memory" {
		if get {
			return matchedRoute{kind: "list"}, 0
		}
		if post {
			return matchedRoute{kind: "create"}, 0
		}
		return matchedRoute{}, 404
	}
	if len(parts) == 4 && parts[0] == "team" && parts[1] == "v1" && parts[2] == "memory" {
		switch parts[3] {
		case "usage":
			if get {
				return matchedRoute{kind: "usage"}, 0
			}
			return matchedRoute{}, 405
		case "get":
			if post {
				return matchedRoute{kind: "get"}, 0
			}
			return matchedRoute{}, 405
		}
	}
	if len(parts) == 4 && parts[0] == "team" && parts[1] == "v1" && parts[2] == "presence" {
		switch parts[3] {
		case "heartbeat":
			if post {
				return matchedRoute{kind: "presence_heartbeat"}, 0
			}
			return matchedRoute{}, 405
		}
	}
	if len(parts) == 3 && parts[0] == "team" && parts[1] == "v1" && parts[2] == "presence" {
		if get {
			return matchedRoute{kind: "presence_get"}, 0
		}
		return matchedRoute{}, 405
	}
	if len(parts) == 5 && parts[0] == "team" && parts[1] == "v1" && parts[2] == "memory" && recordID.MatchString(parts[3]) {
		switch parts[4] {
		case "versions":
			if get {
				return matchedRoute{kind: "versions", id: parts[3]}, 0
			}
			return matchedRoute{}, 405
		case "approve":
			if post {
				return matchedRoute{kind: "approve", id: parts[3]}, 0
			}
			return matchedRoute{}, 405
		case "retract":
			if post {
				return matchedRoute{kind: "retract", id: parts[3]}, 0
			}
			return matchedRoute{}, 405
		case "purge":
			if post {
				return matchedRoute{kind: "purge", id: parts[3]}, 0
			}
			return matchedRoute{}, 405
		}
	}
	return matchedRoute{}, 404
}

func (p *Proxy) expert(ctx context.Context, identity Identity, requested string, w http.ResponseWriter) (string, bool) {
	if requested == "" {
		return "multica:user:" + identity.ActorID, true
	}
	if !uuid.MatchString(requested) {
		writeError(w, 400, "expertAgentId must be an agent id")
		return "", false
	}
	if identity.AgentInWorkspace == nil {
		writeError(w, 403, "agent is not in this workspace")
		return "", false
	}
	ok, err := identity.AgentInWorkspace(ctx, requested)
	if err != nil {
		writeError(w, 503, "multica did not answer the agent lookup")
		return "", false
	}
	if !ok {
		writeError(w, 403, "agent is not in this workspace")
		return "", false
	}
	return "multica:agent:" + requested, true
}

func (p *Proxy) lookupRecords(w http.ResponseWriter, ctx context.Context, ids []string, query url.Values) {
	seen := make(map[string]struct{}, len(ids))
	records := make([]json.RawMessage, 0, len(ids))
	missing := make([]string, 0)
	encoded := query.Encode()
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		resp, err := p.request(ctx, http.MethodGet, "/team/v1/memory/"+url.PathEscape(id)+"?"+encoded, nil, "")
		if err != nil {
			writeError(w, http.StatusBadGateway, "moct backend is unreachable")
			return
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if rerr != nil {
			writeError(w, http.StatusBadGateway, "failed to read moct response")
			return
		}
		if resp.StatusCode == http.StatusNotFound {
			missing = append(missing, id)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(raw)
			return
		}
		var out struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &out) != nil || out.ID != id {
			missing = append(missing, id)
			continue
		}
		records = append(records, json.RawMessage(raw))
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records, "missing": missing})
}

func (p *Proxy) lookup(ctx context.Context, identity Identity, id string) (bool, string, error) {
	q := url.Values{"workspaceId": {"multica:ws:" + identity.WorkspaceID}, "expertId": {"multica:user:" + identity.ActorID}, "all": {"1"}}
	resp, err := p.request(ctx, http.MethodGet, "/team/v1/memory/"+url.PathEscape(id)+"?"+q.Encode(), nil, "")
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, "", nil
	}
	var out struct {
		ID          string  `json:"id"`
		WorkspaceID *string `json:"workspaceId"`
		Home        struct {
			Kind string `json:"kind"`
			Ref  string `json:"ref"`
		} `json:"home"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&out) != nil || out.ID != id {
		return false, "", nil
	}
	ws := ""
	if out.WorkspaceID != nil {
		ws = *out.WorkspaceID
	}
	// M-542 Role-knowledge containment. A null-workspace record homed on an
	// expert follows that expert across workspaces on moct-be's side, so the
	// proxy contains it: a home expert that is a Role in this workspace owns
	// the knowledge here (visible); a home expert that lives in no workspace
	// this server can see — a Role from another workspace — stays hidden.
	// Every other shape keeps the legacy allowance, so existing same-workspace
	// Agent notes (versions, approve, retract) work exactly as before.
	if ws == "" && out.Home.Kind == "expert" {
		if expertID, ok := strings.CutPrefix(out.Home.Ref, "multica:agent:"); ok && uuid.MatchString(expertID) {
			if identity.RoleInWorkspace != nil {
				isRole, rerr := identity.RoleInWorkspace(ctx, expertID)
				if rerr != nil {
					return false, "", rerr
				}
				if isRole {
					return true, ws, nil
				}
			}
			if identity.AgentInWorkspace != nil {
				inWorkspace, aerr := identity.AgentInWorkspace(ctx, expertID)
				if aerr != nil {
					return false, "", aerr
				}
				if !inWorkspace {
					return false, "", nil
				}
			}
		}
	}
	return ws == "multica:ws:"+identity.WorkspaceID || ws == "", ws, nil
}

func (p *Proxy) status(w http.ResponseWriter, r *http.Request) {
	resp, err := p.request(r.Context(), http.MethodGet, "/team/v1/health", nil, "")
	reachable := err == nil && resp.StatusCode != 504
	schema := any(nil)
	ok := false
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			var payload struct {
				OK     bool `json:"ok"`
				Schema int  `json:"schema"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload) == nil {
				ok = payload.OK
				if payload.Schema > 0 {
					schema = payload.Schema
				}
			}
		}
	}
	writeJSON(w, 200, map[string]any{"ok": ok, "schema": schema, "reachable": reachable})
}
func (p *Proxy) relay(w http.ResponseWriter, r *http.Request, method, path string, body []byte, bearer string) {
	resp, err := p.request(r.Context(), method, path, body, bearer)
	if err != nil {
		writeError(w, 502, "moct-be is unreachable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		writeError(w, 502, "moct-be answered a redirect")
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20+1))
	if err != nil || len(data) > 2<<20 {
		writeError(w, 502, "moct proxy failure")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}
func (p *Proxy) request(ctx context.Context, method, path string, body []byte, bearer string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Only human write relays pass a bearer; reads, lookup and health never
	// carry a credential (M-1167).
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return p.client.Do(req)
}

type requestError struct {
	status  int
	message string
}

func readBody(r *http.Request) ([]byte, *requestError) {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, &requestError{400, "invalid request body"}
	}
	if len(b) > maxBody {
		return nil, &requestError{413, "body too large"}
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return []byte("{}"), nil
	}
	var x map[string]json.RawMessage
	if json.Unmarshal(b, &x) != nil || x == nil {
		return nil, &requestError{400, "invalid request body"}
	}
	return b, nil
}
func safeOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	host := strings.Trim(u.Hostname(), "[]")
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": message})
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
