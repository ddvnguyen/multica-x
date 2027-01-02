package daemon

// MOCT seam wiring (M-101; the contract is docs/moct-seam.md, the client is
// server/internal/moct).
//
// Two halves, both on the daemon because the daemon is the only side that
// knows the two facts they need: this host's moct-be URL (loopback, so the
// server cannot know it) and the path of the running `multica` binary (the
// command of the stdio MCP server).
//
//  1. pre-run inject — on claim, fetch the memory block for this run's D2
//     refs and hand it to BuildPrompt, which prepends it to the task prompt.
//  2. on-demand tools — add a `moct` stdio MCP server (`multica moct-mcp`)
//     to the task's MCP config, refs passed as env so a tool call can only
//     reach this run's own scope.
//
// Failure contract, on both halves: moct-be down, unreachable, slow or
// answering 5xx degrades to a warning and a run WITHOUT memory. No error
// here is ever returned to the caller, because memory must never block a
// task. The client's own 10s timeout is the only delay a slow moct-be can
// add to a claim.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
	"github.com/multica-ai/multica/server/internal/moct"
)

// moctMemoryServerName is the name the `moct` MCP server gets in every task's
// MCP config. Fixed by the contract; also the name an agent will see on its
// tools. It is a bare TOML key, which Codex's config writer requires.
const moctMemoryServerName = "moct"

// Role-scoped pre-run MOCT memory token ceilings.
const (
	moctBudgetEngineer     = 700
	moctBudgetArchitect    = 1500
	moctBudgetOrchestrator = 500
	moctBudgetDefault      = moctBudgetEngineer
	// moctClaimAgentRoleEnv mirrors handler.mmxClaimAgentRoleEnv on claim
	// payloads so role-scoped budgets work without modifying upstream structs.
	moctClaimAgentRoleEnv = "MULTICA_AGENT_ROLE"
)

// moctRoleBudget resolves the pre-run memory token ceiling for task's role:
// 700 for Engineer, 1500 for Architect, 500 for Orchestrator, and a safe
// default (700) for unclassified roles.
func moctRoleBudget(task Task) int {
	if task.WakeToolsMode == "orchestrator" || strings.TrimSpace(task.OrchestratorWakeBatch) != "" {
		return moctBudgetOrchestrator
	}
	if task.Agent != nil {
		if budget, ok := moctBudgetForRoleString(task.Agent.CustomEnv[moctClaimAgentRoleEnv]); ok {
			return budget
		}
		if budget, ok := moctBudgetForRoleString(task.Agent.Name); ok {
			return budget
		}
	}
	if task.IsLeaderTask {
		return moctBudgetOrchestrator
	}
	return moctBudgetDefault
}

func moctBudgetForRoleString(raw string) (int, bool) {
	role := strings.ToLower(strings.TrimSpace(raw))
	if role == "" {
		return 0, false
	}
	switch {
	case role == "orchestrator" || role == "management" || role == "leader" || role == "lead" || strings.Contains(role, "orchestrator"):
		return moctBudgetOrchestrator, true
	case role == "architect" || role == "planning" || strings.Contains(role, "architect"):
		return moctBudgetArchitect, true
	case role == "engineer" || role == "worker" || role == "developer" || role == "coder" || strings.Contains(role, "engineer"):
		return moctBudgetEngineer, true
	default:
		return 0, false
	}
}

// moctInjectPrompt fetches and renders the pre-run memory block for task, and
// reports the memory part of the run's init-context row.
//
// Returns "" when the seam is off on this daemon, the workspace switched the
// pre-run block off (S2-C, M-123), or anything went wrong — the caller simply
// does not add the prompt option, and the task prompt is then byte-identical to
// what it was before this feature existed.
//
// The part report is returned on EVERY path, including the empty ones: a run
// with no memory is a legitimate outcome, but "no memory because the workspace
// turned it off" and "no memory because moct-be was down" are different facts
// and the run row has to say which one happened (M-140).
func moctInjectPrompt(ctx context.Context, baseURL string, task Task, logger *slog.Logger) (string, initctx.PartReport) {
	budget := moctRoleBudget(task)
	if strings.TrimSpace(baseURL) == "" {
		return "", initctx.PartReport{
			Part:     initctx.PartMemory,
			Budget:   budget,
			Measured: true,
			Note:     "MOCT seam is off on this daemon (no moct base URL); no memory was injected",
		}
	}
	// The switch only ever subtracts. A nil flag is a claim from a server that
	// predates it (or a workspace read that failed on the server side), and the
	// run then gets memory exactly as it did before the switch existed.
	if !moctMemoryInjectEnabled(task) {
		return "", initctx.PartReport{
			Part:     initctx.PartMemory,
			Budget:   budget,
			Measured: true,
			Note:     "the workspace switched the pre-run memory block off (S2-C, M-123)",
		}
	}
	params, ok := moctScopeParams(task)
	if !ok {
		return "", initctx.PartReport{
			Part:     initctx.PartMemory,
			Budget:   budget,
			Measured: true,
			Note:     "task carries no workspace or agent identity, so there is no memory scope to read",
		}
	}
	// Cap the block at the active role's memory budget instead of accepting
	// whatever moct-be's own configured inject budget happens to be. A run that
	// implements a Role (M-542) asks twice — the Role's read-only scope and the
	// run Agent's own — so the role budget is partitioned across the two calls
	// and the combined rendered block is bounded by the same role ceiling.
	// moctReadExpert derefs the claim's Role scope: absent on Role-less runs
	// and on claims from servers that predate Roles, which keeps the
	// single-expert seam byte-identical for both.
	readExpert := moctReadExpert(task)
	if readExpert == "" {
		params.LayerTokens = budget
	} else {
		params.LayerTokens = budget / 2
	}
	client, err := moct.NewClient(moct.Config{BaseURL: baseURL})
	if err != nil {
		// A URL that cannot even be parsed is a configuration bug, not an
		// outage: say so loudly enough to find, then run without memory.
		if logger != nil {
			logger.Warn("moct: base URL invalid; running without memory",
				"base_url", baseURL, "error", err)
		}
		return "", initctx.PartReport{
			Part:     initctx.PartMemory,
			Budget:   budget,
			Measured: true,
			Note:     "this daemon's moct base URL does not parse; the run went without memory",
		}
	}
	injection, err := client.Inject(ctx, params)
	if err != nil {
		if logger != nil {
			logger.Warn("moct: pre-run inject failed; running without memory",
				"task_id", task.ID, "error", err)
		}
		return "", initctx.PartReport{
			Part:     initctx.PartMemory,
			Budget:   budget,
			Measured: true,
			Note:     "moct pre-run inject failed; the run went without memory",
		}
	}
	// M-542: widen the block to the implemented Role's scope. The second call
	// is bounded by the remaining half of the role budget and degrades the same
	// way: a Role-side failure loses the Role section, never the run's own
	// memory and never the run.
	var roleInjection *moct.Injection
	if readExpert != "" {
		roleParams := params
		roleParams.ExpertID = readExpert
		roleParams.LayerTokens = budget - params.LayerTokens
		if role, rerr := client.Inject(ctx, roleParams); rerr != nil {
			if logger != nil {
				logger.Warn("moct: role pre-run inject failed; running on agent memory only",
					"task_id", task.ID, "error", rerr)
			}
		} else {
			roleInjection = role
		}
	}
	if roleInjection == nil {
		rendered := buildMoctSingleMemory(injection, budget)
		return rendered.block, moctMemoryPart(rendered, injection, budget)
	}
	dual := buildMoctDualMemoryWithBudget(roleInjection, injection, budget)
	return dual.block, moctMemoryDualPart(dual, budget)
}

// moctSingleMemory is a single-scope inject rendered once for both the prompt
// block and the init-context report, enforcing the role ceiling.
type moctSingleMemory struct {
	block   string
	entries []initctx.MemoryEntry
	trimmed bool
	dropped []string
}

// moctMemoryPart is the memory row for a run. An empty block is reported with
// the reason moct-be gave (or its silence), and a non-empty one names any
// records that were deferred so the row does not read as "this is all the
// memory there is".
func moctMemoryPart(rendered moctSingleMemory, injection *moct.Injection, budget int) initctx.PartReport {
	part := initctx.PartReport{
		Part:     initctx.PartMemory,
		Budget:   budget,
		Measured: true,
		Tokens:   initctx.Estimate(rendered.block),
		Trimmed:  rendered.trimmed,
		Dropped:  rendered.dropped,
	}
	if injection == nil || len(rendered.entries) == 0 {
		if rendered.trimmed {
			part.Note = fmt.Sprintf("all %d entries exceeded the %d-token role budget and were deferred to the moct MCP tools", len(rendered.dropped), budget)
			return part
		}
		part.Note = "moct returned no entries for this run's scope"
		return part
	}
	note := fmt.Sprintf("%d entries at moct-be's inject budget of %d tokens", len(rendered.entries), budget)
	deferredCount := injection.Omitted + len(rendered.dropped)
	if deferredCount > 0 || len(injection.Index) > 0 {
		note += fmt.Sprintf("; %d records were deferred to the moct MCP tools", deferredCount)
	}
	part.Note = note
	part.Entries = rendered.entries
	return part
}

// moctScopeParams builds the D2 refs of one claimed task. A task with no
// workspace or agent has no identity to read memory as, so the caller skips
// the seam entirely rather than sending a ref moct-be will reject.
func moctScopeParams(task Task) (moct.InjectParams, bool) {
	if task.WorkspaceID == "" || task.AgentID == "" {
		return moct.InjectParams{}, false
	}
	params := moct.InjectParams{
		WorkspaceID: moct.WorkspaceRef(task.WorkspaceID),
		ExpertID:    moct.ExpertRef(task.AgentID),
	}
	// Both refs are optional buckets: empty means "skip it", and a task that
	// is not attached to an issue or project simply narrows to team + expert
	// memory (docs/moct-seam.md).
	if task.IssueID != "" {
		params.TaskRef = moct.IssueRef(task.IssueID)
	}
	if task.ProjectID != "" {
		params.ChannelRef = moct.ProjectRef(task.ProjectID)
	}
	return params, true
}

// moctHeadingMaxRunes bounds an entry title inside its markdown heading. A
// memory title is agent-written and may contain newlines, which would end the
// heading and let the rest of the title read as its own instruction line.
const moctHeadingMaxRunes = 200

// moctDeferredRecordsNote is the one way out of a block: records that did not
// fit are still readable through the `moct` MCP tools.
const moctDeferredRecordsNote = "Some records did not fit above; read them with the `moct` MCP tools `memory_search` and `memory_get`.\n\n"

// formatMoctInjectEntry renders one entry as its heading plus trimmed body.
func formatMoctInjectEntry(entry moct.Entry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#### [%s] %s\n\n", moctOneLine(entry.Type, 64), moctHeading(entry))
	if body := strings.TrimSpace(entry.Body); body != "" {
		b.WriteString(body)
		b.WriteString("\n\n")
	}
	return b.String()
}

// renderMoctInjectBlock turns inject entries into the prompt block, or "" when
// there is nothing to say — an empty block would only cost tokens and tell the
// agent that memory exists when it does not.
func renderMoctInjectBlock(injection *moct.Injection) string {
	return buildMoctSingleMemory(injection, 0).block
}

// buildMoctSingleMemory renders a single-scope inject block bounded by budget
// tokens (when budget > 0) so the rendered block never exceeds the role ceiling.
func buildMoctSingleMemory(injection *moct.Injection, budget int) moctSingleMemory {
	if injection == nil || len(injection.Entries) == 0 {
		return moctSingleMemory{}
	}
	const header = "## MOCT memory (pre-run inject)\n\n"
	deferred := moctDefersRecords(injection)
	var entriesBuf strings.Builder
	kept := make([]initctx.MemoryEntry, 0, len(injection.Entries))
	var dropped []string

	for _, entry := range injection.Entries {
		chunk := formatMoctInjectEntry(entry)
		if budget > 0 {
			extra := 0
			if deferred || len(dropped) > 0 {
				extra = len(moctDeferredRecordsNote)
			}
			if initctx.EstimateBytes(len(header)+entriesBuf.Len()+len(chunk)+extra) > budget {
				dropped = append(dropped, entry.ID)
				continue
			}
		}
		entriesBuf.WriteString(chunk)
		kept = append(kept, initctx.MemoryEntry{
			ID: entry.ID, Type: entry.Type, Title: entry.Title, Body: entry.Body,
		})
	}
	if len(kept) == 0 {
		return moctSingleMemory{
			trimmed: len(dropped) > 0,
			dropped: dropped,
		}
	}
	var b strings.Builder
	b.WriteString(header)
	b.WriteString(entriesBuf.String())
	if (deferred || len(dropped) > 0) && (budget <= 0 || initctx.EstimateBytes(b.Len()+len(moctDeferredRecordsNote)) <= budget) {
		b.WriteString(moctDeferredRecordsNote)
	}
	return moctSingleMemory{
		block:   b.String(),
		entries: kept,
		trimmed: len(dropped) > 0,
		dropped: dropped,
	}
}

// moctReadExpert is the claim's Role knowledge scope, or "" when this run
// implements no Role. The server sends a full D2 expert ref
// (multica:agent:<role uuid>), which is used verbatim as the inject expertId
// and the MOCT_READ_EXPERT_ID env value.
func moctReadExpert(task Task) string {
	if task.MoctReadExpertID == nil {
		return ""
	}
	return strings.TrimSpace(*task.MoctReadExpertID)
}

// moctDualMemory is a dual-scope inject rendered once for both consumers: the
// prompt block the model reads and the run row the report carries. Both come
// from one deduped walk, so the note's counts are exactly the entries the
// block lists (M-643).
type moctDualMemory struct {
	block   string
	role    int
	agent   int
	entries []initctx.MemoryEntry
	trimmed bool
	dropped []string
}

// buildMoctDualMemory merges the Role and Agent injects into one prompt block.
func buildMoctDualMemory(role, agent *moct.Injection) moctDualMemory {
	return buildMoctDualMemoryWithBudget(role, agent, 0)
}

// buildMoctDualMemoryWithBudget merges the Role and Agent injects into one
// prompt block bounded by budget tokens (when budget > 0). The Role section is
// labeled read-only so the model never treats shared knowledge as its own
// writable profile. A record present in both scopes renders once, in the Role
// section, and counts for Role there, so the two counts always add up to the
// number of entries the block lists (M-643).
func buildMoctDualMemoryWithBudget(role, agent *moct.Injection, budget int) moctDualMemory {
	seen := map[string]struct{}{}
	roleCandidates := moctUniqueEntries(role, seen)
	agentCandidates := moctUniqueEntries(agent, seen)
	if len(roleCandidates) == 0 && len(agentCandidates) == 0 {
		return moctDualMemory{}
	}
	const (
		blockHeader = "## MOCT memory (pre-run inject)\n\n"
		roleHeader  = "### Role memory (read-only)\n\n"
		agentHeader = "### Agent memory\n\n"
	)
	deferred := moctDefersRecords(role) || moctDefersRecords(agent)
	usedBytes := len(blockHeader)
	var roleBuf, agentBuf strings.Builder
	var roleKept, agentKept []moct.Entry
	var dropped []string

	fitSection := func(candidates []moct.Entry, secHeader string, buf *strings.Builder, kept *[]moct.Entry) {
		for _, entry := range candidates {
			chunk := formatMoctInjectEntry(entry)
			addBytes := len(chunk)
			if len(*kept) == 0 {
				addBytes += len(secHeader)
			}
			if budget > 0 {
				extra := 0
				if deferred || len(dropped) > 0 {
					extra = len(moctDeferredRecordsNote)
				}
				if initctx.EstimateBytes(usedBytes+addBytes+extra) > budget {
					dropped = append(dropped, entry.ID)
					continue
				}
			}
			usedBytes += addBytes
			buf.WriteString(chunk)
			*kept = append(*kept, entry)
		}
	}
	fitSection(roleCandidates, roleHeader, &roleBuf, &roleKept)
	fitSection(agentCandidates, agentHeader, &agentBuf, &agentKept)

	m := moctDualMemory{
		role:    len(roleKept),
		agent:   len(agentKept),
		trimmed: len(dropped) > 0,
		dropped: dropped,
	}
	if m.role == 0 && m.agent == 0 {
		return m
	}
	var b strings.Builder
	b.WriteString(blockHeader)
	if m.role > 0 {
		b.WriteString(roleHeader)
		b.WriteString(roleBuf.String())
	}
	if m.agent > 0 {
		b.WriteString(agentHeader)
		b.WriteString(agentBuf.String())
	}
	// One way out per block: both scopes defer into the same tools, so a
	// second copy would only spend tokens (M-643).
	if (deferred || m.trimmed) && (budget <= 0 || initctx.EstimateBytes(b.Len()+len(moctDeferredRecordsNote)) <= budget) {
		b.WriteString(moctDeferredRecordsNote)
	}
	m.block = b.String()
	m.entries = make([]initctx.MemoryEntry, 0, m.role+m.agent)
	for _, entries := range [][]moct.Entry{roleKept, agentKept} {
		for _, entry := range entries {
			m.entries = append(m.entries, initctx.MemoryEntry{
				ID: entry.ID, Type: entry.Type, Title: entry.Title, Body: entry.Body,
			})
		}
	}
	return m
}

// moctUniqueEntries returns the records of one inject that no earlier section
// rendered, and marks them seen. Ids repeat because both reads return the
// shared team/project records; an id therefore renders at most once per block
// (M-643).
func moctUniqueEntries(injection *moct.Injection, seen map[string]struct{}) []moct.Entry {
	if injection == nil {
		return nil
	}
	var unique []moct.Entry
	for _, entry := range injection.Entries {
		if _, dup := seen[entry.ID]; dup {
			continue
		}
		seen[entry.ID] = struct{}{}
		unique = append(unique, entry)
	}
	return unique
}

// moctDefersRecords reports whether an inject left records out of the block.
func moctDefersRecords(injection *moct.Injection) bool {
	return injection != nil && (injection.Omitted > 0 || len(injection.Index) > 0)
}

// moctMemoryDualPart is the memory row for a dual-scope run: what each section
// actually rendered, so the row never reads as "this is all the memory there
// is" and never claims more than the block lists (M-643).
func moctMemoryDualPart(m moctDualMemory, budget int) initctx.PartReport {
	part := initctx.PartReport{
		Part:     initctx.PartMemory,
		Budget:   budget,
		Measured: true,
		Tokens:   initctx.Estimate(m.block),
		Trimmed:  m.trimmed,
		Dropped:  m.dropped,
	}
	if m.block == "" {
		if m.trimmed {
			part.Note = fmt.Sprintf("all %d entries exceeded the %d-token role budget and were deferred to the moct MCP tools", len(m.dropped), budget)
			return part
		}
		part.Note = "moct returned no entries for this run's agent or role scope"
		return part
	}
	note := fmt.Sprintf("%d role (read-only) + %d agent entries at moct-be's inject budget of %d tokens", m.role, m.agent, budget)
	if len(m.dropped) > 0 {
		note += fmt.Sprintf("; %d records were deferred to the moct MCP tools", len(m.dropped))
	}
	part.Note = note
	part.Entries = m.entries
	return part
}

// moctHeading is an entry's title, single-line and bounded. The id stands in
// when a record has no title, so an entry is never an empty heading.
func moctHeading(entry moct.Entry) string {
	if title := moctOneLine(entry.Title, moctHeadingMaxRunes); title != "" {
		return title
	}
	return entry.ID
}

// moctOneLine collapses every whitespace run (newlines included) to one space
// and truncates to max runes, keeping hostile or sloppy memory text from
// breaking out of the line it was given.
func moctOneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if max <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return s
}

// M-1167: per-agent MOCT bearer credentials.
//
// MOCT_AGENT_TOKENS is a JSON object mapping an agent ref
// ("multica:agent:<uuid>") to the raw bearer token moct-be binds to that
// agent in its own MOCT_TEAM_TOKENS registry:
//
//	{"multica:agent:<uuid>": "<32+-char token>"}
//
// MOCT_AGENT_TOKENS_FILE names a 0600 file holding that JSON; when set it is
// the only source, so raw JSON never has to survive a systemd EnvironmentFile
// line. The map is parsed once at daemon startup (Config.MoctAgentTokens) and
// handed to moctMCPConfig, which adds MOCT_TEAM_TOKEN only for the run's own
// ExpertID. An unmapped agent gets no token: reads still work, writes answer
// 401 and surface as a tool error. No token or agent id is ever logged.
const (
	moctAgentTokensEnv     = "MOCT_AGENT_TOKENS"
	moctAgentTokensFileEnv = "MOCT_AGENT_TOKENS_FILE"
	moctMinTokenLength     = 32
)

var moctAgentRefPattern = regexp.MustCompile(`^multica:agent:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// loadMoctAgentTokens prefers the 0600 file when its path is set; a set but
// unreadable file fails closed instead of falling back to inline env.
func loadMoctAgentTokens(file, inline string) map[string]string {
	if path := strings.TrimSpace(file); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("moct: MOCT_AGENT_TOKENS_FILE is not readable; agent memory writes will answer 401 until provisioned")
			return map[string]string{}
		}
		return parseMoctAgentTokens(string(data))
	}
	return parseMoctAgentTokens(inline)
}

// parseMoctAgentTokens decodes the agent credential registry. Malformed
// entries are ignored with one warning that names no token and no agent id.
func parseMoctAgentTokens(raw string) map[string]string {
	out := map[string]string{}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		slog.Warn("moct: ignoring MOCT_AGENT_TOKENS: not a valid JSON object")
		return out
	}
	rejected := 0
	for ref, value := range parsed {
		token, ok := value.(string)
		if !ok || !moctAgentRefPattern.MatchString(ref) || len(token) < moctMinTokenLength || strings.ContainsAny(token, " \t\r\n") {
			rejected++
			continue
		}
		out[ref] = token
	}
	if rejected > 0 {
		slog.Warn("moct: ignoring malformed MOCT_AGENT_TOKENS entries", "count", rejected)
	}
	return out
}

// moctMCPConfig builds the MCP overlay entry that gives a run the `moct`
// tools, or ok=false when the seam must stay out of this run's config: the
// seam is off, the task carries no identity, this host's moct-be URL does not
// parse, or the running multica binary cannot be located.
//
// Refs travel as ENV, never as tool arguments (docs/moct-seam.md): the tool
// schemas then cannot even express a request outside this run's scope. The
// run's own agent credential (agentTokens keyed by ExpertID) travels as
// MOCT_TEAM_TOKEN when provisioned; absent, reads still work and writes 401.
func moctMCPConfig(baseURL string, task Task, agentTokens map[string]string) (json.RawMessage, bool) {
	if !moctMemoryInjectEnabled(task) {
		return nil, false
	}
	if strings.TrimSpace(baseURL) == "" {
		return nil, false
	}
	params, ok := moctScopeParams(task)
	if !ok {
		return nil, false
	}
	// Validate once here rather than letting a malformed URL fail the child's
	// handshake: an MCP server that cannot start takes an ACP/dsh session down
	// with it (see server/pkg/agent/acp_session.go), which would be exactly the
	// "memory blocks a task" failure the seam contract forbids.
	if _, err := moct.NewClient(moct.Config{BaseURL: baseURL}); err != nil {
		return nil, false
	}
	executable, err := resolveSelfExecutable()
	if err != nil || strings.TrimSpace(executable) == "" {
		return nil, false
	}
	env := map[string]string{
		"MOCT_BASE_URL":     strings.TrimSpace(baseURL),
		"MOCT_WORKSPACE_ID": params.WorkspaceID,
		"MOCT_EXPERT_ID":    params.ExpertID,
		// The stdio server reads the task home from here when a note does not
		// name one, so every write a run makes lands on its own issue.
		"MOCT_TASK_REF": params.TaskRef,
	}
	if params.ChannelRef != "" {
		env["MOCT_CHANNEL_REF"] = params.ChannelRef
	}
	// M-542: widen this run's reads to the implemented Role's scope. Absent
	// on Role-less runs, so their MCP config is byte-identical to before.
	// Writes stay attributed to MOCT_EXPERT_ID; moctmcp refuses any note
	// aimed at another expert home before it reaches moct-be.
	if readExpert := moctReadExpert(task); readExpert != "" {
		env["MOCT_READ_EXPERT_ID"] = readExpert
	}
	// M-1167: the run's own agent credential, keyed by its write identity.
	if token := strings.TrimSpace(agentTokens[params.ExpertID]); token != "" {
		env["MOCT_TEAM_TOKEN"] = token
	}
	raw, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		moctMemoryServerName: map[string]any{
			"command": strings.TrimSpace(executable),
			"args":    []string{"moct-mcp"},
			"env":     env,
		},
	}})
	if err != nil {
		// Unreachable for this shape (a map of strings), kept so the function
		// has no error return to forget at the callsite.
		return nil, false
	}
	return raw, true
}
