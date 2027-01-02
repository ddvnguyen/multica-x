package moctmcp

// The tool surface, fixed by docs/moct-seam.md out-path 2. Descriptions are
// written for the agent that will read them, because the only way it learns
// moct-be's write rules (pending approval, near-duplicate holds, the types a
// task home accepts) is what this list tells it.

// toolDescriptors returns the tools/list payload.
func toolDescriptors() []map[string]any {
	return []map[string]any{
		{
			"name":        "memory_search",
			"description": "Search the MOCT team memory visible to this run: workspace-wide conventions and decisions, this agent's own knowledge profile, and this issue's/project's records. Scope tags are OR-ed, so team records appear for every search in the workspace; narrow with q keywords. Use this before asking a question the team may already have answered.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"q": map[string]any{
						"type":        "string",
						"description": "Keywords; every word must match the record's title or body.",
					},
					"types": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Filter by record type: rule, decision, convention, how_to_work, task, branch.",
					},
					"homes": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Filter by record home kind: task, channel, team, expert.",
					},
					"status": map[string]any{
						"type":        "string",
						"description": "Record status, or \"all\". Empty means moct-be's default (active only).",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Page size, 1..20. Empty means moct-be's default.",
						"minimum":     1,
						"maximum":     20,
					},
					"cursor": map[string]any{
						"type":        "string",
						"description": "nextCursor from a previous search result.",
					},
				},
			},
		},
		{
			"name":        "memory_get",
			"description": "Fetch full MOCT memory records by id (1..10 per call) — for records listed by a search or named in a pre-run inject index. Ids this run may not see come back in \"missing\", never as data.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"ids"},
				"properties": map[string]any{
					"ids": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Record ids, 1 to 10.",
						"minItems":    1,
						"maxItems":    10,
					},
				},
			},
		},
		{
			"name":        "memory_note",
			"description": "Write one record to the MOCT team memory, scoped to this run. Defaults to this issue's task home (or the team home when the run has no issue); workspace and author come from the run's identity and cannot be overridden. Pass {\"kind\":\"team\"} without a ref for a team-wide record — this run's workspace is filled in. Rules: a near-duplicate title holds the write and returns nearMatches without a record — resend with confirmNew:true to write it anyway. Under moct-be's default expertApproval setting, a worker's rule/decision/how_to_work is saved as \"pending\" and does NOT inject into future runs until a human approves it (the response notice says so); a convention activates immediately. A task home accepts type \"decision\" only, and a decision needs attrs.decidedBy and attrs.sourceRef. To replace your own record, write the new one with supersedes:<old id> (the old record retires once this one is active; superseding another author's record is refused). To withdraw your own record with no replacement, call with retract:<id> plus its baseVersion as retractVersion.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"type", "title", "body"},
				"properties": map[string]any{
					"type": map[string]any{
						"type":        "string",
						"description": "Record type: decision, convention, rule, how_to_work, task, branch.",
					},
					"title": map[string]any{
						"type":        "string",
						"description": "Short title. Near-duplicate titles are held for confirmation.",
					},
					"body": map[string]any{
						"type":        "string",
						"description": "The record's content.",
					},
					"attrs": map[string]any{
						"type":        "object",
						"description": "Type-specific attributes, e.g. decidedBy and sourceRef for a decision.",
					},
					"home": map[string]any{
						"type":        "object",
						"description": "{kind, ref} with kind one of task, channel, team, expert. Defaults to this issue's task home, or the team home when the run has no issue. {\"kind\":\"team\"} without a ref fills in this run's workspace.",
						"properties": map[string]any{
							"kind": map[string]any{"type": "string"},
							"ref":  map[string]any{"type": "string"},
						},
					},
					"confirmNew": map[string]any{
						"type":        "boolean",
						"description": "Resend with true to write anyway after a near-duplicate hold.",
					},
					"supersedes": map[string]any{
						"type":        "string",
						"description": "Record id this note replaces (your own record only). The old record retires once this one is active.",
					},
					"supersedesVersion": map[string]any{
						"type":        "integer",
						"description": "Base version of the superseded record; omit unless you know it changed under you.",
					},
					"retract": map[string]any{
						"type":        "string",
						"description": "Record id to withdraw with no replacement (your own record only). Runs instead of writing a note.",
					},
					"retractVersion": map[string]any{
						"type":        "integer",
						"description": "Base version of the record to retract (from memory_search/memory_get).",
					},
					"retractReason": map[string]any{
						"type":        "string",
						"description": "Optional reason recorded in the version history.",
					},
				},
			},
		},
		{
			"name":        "owner_presence",
			"description": "Check whether the workspace Owner is currently online. Returns ownerOnline (bool), state, lastBeat (RFC3339 or empty), since, and surfaces. The workspace ref comes from the run's env scope; the tool takes no arguments. Fails as a tool error when moct-be is unreachable.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			"name":        "memory_approve",
			"description": "Approve one or more pending MOCT memory records (orchestrator/human only; a worker is refused). Pass record ids (from memory_search/status pending) plus baseVersion from a search/get; optional reason. dry_run returns the current record without mutating (fetched via memory_get, which may bump use_count). Returns per-id results. Approval may be blocked by budget-full (blocked_budget) or self-approval guards.",
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"ids", "baseVersions"},
				"properties": map[string]any{
					"ids": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Record ids to approve, 1..10.",
						"minItems":    1,
						"maxItems":    10,
					},
					"baseVersions": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "integer"},
						"description": "Base version for each id (parallel to ids), from memory_search/memory_get.",
						"minItems":    1,
						"maxItems":    10,
					},
					"reason": map[string]any{
						"type":        "string",
						"description": "Optional reason recorded in version history.",
					},
					"dry_run": map[string]any{
						"type":        "boolean",
						"description": "If true, fetch and return the records without approving.",
					},
				},
			},
		},
		{
			"name":        "memory_reject",
			"description": "Reject (retract) one or more pending MOCT memory records with a reason. Only pending records are accepted. Backend has no distinct reject verb: a pending record is retracted as rejected-retracted. Orchestrator/human may reject any; workers only their own. Pass ids + baseVersions (+ optional reason). dry_run previews (fetched via memory_get, which may bump use_count).",
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"ids", "baseVersions"},
				"properties": map[string]any{
					"ids": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Record ids to reject, 1..10.",
						"minItems":    1,
						"maxItems":    10,
					},
					"baseVersions": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "integer"},
						"description": "Base version for each id (parallel to ids).",
						"minItems":    1,
						"maxItems":    10,
					},
					"reason": map[string]any{
						"type":        "string",
						"description": "Reason recorded in version history (recommended).",
					},
					"dry_run": map[string]any{
						"type":        "boolean",
						"description": "If true, fetch and return the records without rejecting.",
					},
				},
			},
		},
		{
			"name":        "memory_retract",
			"description": "Withdraw one active MOCT memory record (no replacement). Orchestrator/human may retract any; workers only their own. Pass id + baseVersion (+ optional reason). dry_run previews (fetched via memory_get, which may bump use_count).",
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"id", "baseVersion"},
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Record id to retract.",
					},
					"baseVersion": map[string]any{
						"type":        "integer",
						"description": "Base version from memory_search/memory_get.",
					},
					"reason": map[string]any{
						"type":        "string",
						"description": "Optional reason recorded in version history.",
					},
					"dry_run": map[string]any{
						"type":        "boolean",
						"description": "If true, fetch and return the record without retracting.",
					},
				},
			},
		},
		{
			"name":        "memory_update",
			"description": "Edit an existing MOCT memory record's title, body, attrs, pinned, priority, or conflictsWith (baseVersion required). Provide exactly one of text, pinned, priority, or conflictsWith per call. conflictsWith is orchestrator/human only. Orchestrator/human may edit any; workers only their own. Type, home/scope and status are not editable here. dry_run previews (fetched via memory_get, which may bump use_count).",
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"id", "baseVersion"},
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Record id to update.",
					},
					"baseVersion": map[string]any{
						"type":        "integer",
						"description": "Base version from memory_search/memory_get.",
					},
					"title": map[string]any{
						"type":        "string",
						"description": "New title.",
					},
					"body": map[string]any{
						"type":        "string",
						"description": "New body.",
					},
					"attrs": map[string]any{
						"type":        "object",
						"description": "New attrs (replaces).",
					},
					"pinned": map[string]any{
						"type":        "boolean",
						"description": "Pin/unpin.",
					},
					"priority": map[string]any{
						"type":        "integer",
						"description": "New priority.",
					},
					"conflictsWith": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Record ids this record conflicts with (replaces); [] clears.",
					},
					"reason": map[string]any{
						"type":        "string",
						"description": "Optional reason recorded in version history.",
					},
					"dry_run": map[string]any{
						"type":        "boolean",
						"description": "If true, fetch and return the record without updating.",
					},
				},
			},
		},
		{
			"name":        "context_preview",
			"description": "Read-only preview of the MOCT memory injection for this run: which records (L0-L6 layers) would be injected, their token counts, omitted/duplicate/conflict counts, and layer token budget. Uses this run's workspace/agent/issue refs.",
			"annotations": map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"layerTokens": map[string]any{
						"type":        "integer",
						"description": "Override inject layer token budget (0 = moct-be default).",
					},
				},
			},
		},
		{
			"name":        "memory_stats",
			"description": "Read-only counts and total token budgets of MOCT memory records visible to this run, grouped by status, type, and home kind. Aggregates search results (status=all).",
			"annotations": map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": map[string]any{
						"type":        "integer",
						"description": "Page size for aggregation, 1..20 (default 20).",
						"minimum":     1,
						"maximum":     20,
					},
				},
			},
		},
	}
}
