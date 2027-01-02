package execenv

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/runtimeapps"
	"github.com/multica-ai/multica/server/pkg/agent"
)


func writeSubagentSafety(b *strings.Builder) {
	b.WriteString("## Subagent safety\n\n")
	b.WriteString("Subagents read this file but not the appended system prompt, so these rules are repeated here: never use `/tmp` or any system temp directory — write temp files inside your working directory (MUL-4252); ask human questions with the native `ask` tool and plans with `plan`, never in a comment; and never set an issue `done` — `in_review` is the last status an agent writes.\n\n")
}


func writeWorkspaceContextText(b *strings.Builder, raw string) {
	ctxText := strings.TrimRight(raw, " \t\r\n")
	if ctxText == "" {
		return
	}
	b.WriteString("## Workspace Context\n\n")
	b.WriteString(ctxText)
	b.WriteString("\n\n")
}


func writeCommandsCatalogue(b *strings.Builder, desktop, docsEnabled, replyActions bool, statuses []IssueStatusForEnv, statusesOmitted int, hasWorkflow, statusMap, workflowPointer bool) {
	b.WriteString("## Available Commands\n\n")
	if desktop {
		b.WriteString("Prefer `--output json` for structured data. This guide covers the common issue workflow; for other commands run `multica --help` or `multica <command> --help`.\n\n")
	} else {
		b.WriteString("Prefer `--output json` for structured data. The default brief lists only the core agent loop and common issue create/update tasks; for everything else run `multica --help` or `multica <command> --help`.\n\n")
	}
	b.WriteString("### Core\n")
	b.WriteString("- `multica issue get <id> --compact --output json` — issue detail; add `--fields <list>` (e.g. id,title,status,description) to read only some fields.\n")
	b.WriteString("- `multica issue comment list <issue-id> [--roots-only] [--summary] [--thread <comment-id> [--tail N] | --recent N] [--since <RFC3339>] [--compact] --output json` — thread-aware comment reads. Read in two bounded steps: scan with `--roots-only --summary`, then expand one thread with `--thread <id> --tail N`. Careful with `--recent N`: it caps THREADS, not comments, and can return the whole history on a small issue. Resolved-thread folding, paging cursors, and full flag semantics: `--help`.\n")
	b.WriteString("- `multica issue create --title \"...\" [--description-file <path>] [--priority X] [--status X] [--assignee X | --assignee-id <uuid>] [--parent <issue-id>] [--stage N] [--project <project-id>] [--due-date <YYYY-MM-DD>] [--attachment <path>]` — create an issue. Put ")
	if desktop {
		b.WriteString("long descriptions you write")
	} else {
		b.WriteString("agent-authored long descriptions")
	}
	b.WriteString(" in `--description-file <path>` (heredoc stdin can swallow trailing flags, #4182); write that file inside your working directory, never `/tmp` or shared paths.\n")
	b.WriteString("- `multica issue update <id> [--title X] [--description-file <path>] [--priority X] [--status X] [--assignee X] [--parent <issue-id>] [--stage N] [--project <project-id>] [--due-date <YYYY-MM-DD>]` — update fields; pass `--parent \"\"` to clear parent.\n")
	if desktop {
		b.WriteString("- `multica issue assign <id> (--to X | --to-id <uuid> | --unassign)` — change ownership; assigning to an automated participant can start a run.\n")
	} else {
		b.WriteString("- `multica issue assign <id> (--to X | --to-id <uuid> | --unassign)` — change ownership; assigning to an agent can start a run.\n")
	}
	writeIssueStatusCommand(b, statuses, statusesOmitted, hasWorkflow, statusMap, workflowPointer)
	b.WriteString(duplicateOfCommandLine)
	b.WriteString("- `multica issue wakeup <create|list|get|update|disable|trigger|delete|runs|events>` — persist an event, condition or time wakeup on this issue, then finish the current run. When the platform can check the fact itself, use one `--until-*` condition so no run starts before it holds; check the rule's `last_error` for missing PR links or snapshots, which are retried automatically. A wakeup notifies nobody: when a person has to act first (merge, approve, answer), also ask that person, by mention or question. Conditions, PR rules and actor filters: `multica issue wakeup create --help` and the multica-platform issues reference.\n")
	b.WriteString("- `multica issue children <id> [--output json]` — list a parent's sub-issues grouped by stage.\n")
	if docsEnabled {
		b.WriteString("- `multica doc list|search|get|edit|update|move|history|restore|comment|folder` — read and maintain existing workspace docs and folders (the shared knowledge base / SSOT; `doc folder list|update|move`). `doc search <query>` matches titles and content; people may be editing a doc live, so change part of it with `doc edit <id> --old <exact text> --new <text>` (`--old-file` / `--new-file` for multi-line text or anything with code or quotes); `doc update` rewrites the whole doc and needs `--base-revision` from `multica doc get`; `doc comment list <id>` shows the open review threads on a doc and `doc comment add <id> --parent <comment-id>` replies in one; `doc history` / `doc restore` read and roll back versions. Creating a doc or folder (`doc create`, `doc folder create`): follow the Workspace Docs rule under `## Output`.\n")
	}
	if replyActions {
		b.WriteString(commentAddCommandLineWithActions)
	} else {
		b.WriteString("- `multica issue comment add <issue-id> [--content \"...\" | --content-file <path> | --content-stdin] [--parent <comment-id>] [--attachment <path>]` — post a comment. ")
		if desktop {
			b.WriteString("Comments you write")
		} else {
			b.WriteString("Agent-authored bodies")
		}
		b.WriteString(" MUST use `--content-file` with a file inside your working directory; full flags: `multica issue comment add --help`.\n")
	}
	b.WriteString("- `multica repo checkout <url> [--ref <branch-or-sha>] [--fresh]` — repository checkout on a dedicated branch; re-running it keeps a checkout that has uncommitted or unpushed work, or is already on this task's branch, and only fetches; a clean, fully pushed checkout on another branch starts over on a new branch. `--fresh` discards uncommitted and untracked files for a new branch; commits stay on the old branch, so push any you still need first.\n")
	b.WriteString("- `multica app list` / `multica app feishu <args...>` — inspect attached external apps or run CLI-backed apps (such as Feishu / Lark) through Multica's managed auth proxy (never run raw `lark-cli` from `PATH`; use `multica app feishu skills list` for guides, or read `references/connected-apps.md` in `multica-platform`).\n\n")
}


func writeSquadMaintenance(b *strings.Builder) {
	b.WriteString("### Squad maintenance\n")
	b.WriteString("- `multica squad member set-role <squad-id> --member-id <id> --member-type <agent|member> --role <role> [--output json]` — change role in place (use this instead of remove+add).\n\n")
}


func writeWorkflowStatusPointer(b *strings.Builder, enabled bool) {
	if !enabled {
		return
	}
	b.WriteString("  - When the per-turn message carries a `[Project workflow]`, its statuses and commands are this issue's contract and override the list above.\n")
}


func truncateOnRuneBoundary(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}


func desktopWorkflowCopy(prose string, desktop bool) string {
	if !desktop {
		return prose
	}
	prose = strings.ReplaceAll(prose, "Agent Identity", "Task Identity")
	prose = strings.ReplaceAll(prose, "cause of agents acting on stale or incomplete instructions", "cause of stale or incomplete work")
	prose = strings.ReplaceAll(prose, "a human step or another agent", "a human step or another automated participant")
	return strings.ReplaceAll(prose, "an agent-assigned", "an assigned")
}


func writeAskPlanRule(b *strings.Builder, kind taskKind) {
	writeAskPlanRuleForProvider(b, kind, "")
}


func writeAskPlanRuleForProvider(b *strings.Builder, kind taskKind, provider string) {
	b.WriteString("## Asking a human\n\n")
	if kind == kindChat {
		b.WriteString("This is a chat session: a live conversation with the user. Ask in your chat reply when you need a human decision; there is no issue task to park and no `ask` card to file here.\n\n")
		return
	}
	if !kind.hasIssueContext() {
		return
	}
	if provider == "opencode" {
		// opencode CodeMode keeps MCP servers out of the model's tool list:
		// they are reachable only from inside the `execute` tool (M-915).
		b.WriteString("On an issue task, if you need a human decision, call the `ask` MCP tool inside `execute`: `await tools.multica.ask({...})`. Plans go through the `plan` MCP tool inside `execute`: `await tools.multica.plan({...})`. MCP servers are not in your top-level tool list: if you cannot see the schema, find it with `search({namespace:\"multica\"})` first. Never ask a human in a comment, in chat text or in your final output. Never end a comment with a question to the Owner. A decision already covered by the approved plan or the Owner's recorded decisions is taken, not asked.\n\n")
		b.WriteString("This rule wins over any skill, `agent` instruction or workspace text that tells you to post a plan or grilling question for the Owner as a comment. `plan` works only while the issue is `backlog`, `todo` or `planing_2`; move it to `planing_2` with `--no-start` first. Only a human can give a `plan` verdict: a plan that another `agent` approves goes in a comment that mentions that `agent`, never the Owner.\n\n")
		b.WriteString("If `execute` cannot reach these tools (runtime cannot call it, task has no issue), do not ask in free text. Set the issue to `blocked` (or `wait_for_decision` where your workflow has it) and post ONE comment that names the missing tool and states the question. Stop.\n\n")
		return
	}
	if provider == "dsh" {
		// dsh exposes MCP servers natively with mcp__server__tool naming (M-915).
		b.WriteString("On an issue task, if you need a human decision, call the `mcp__multica__ask` tool. Plans go through `mcp__multica__plan`. Never ask a human in a comment, in chat text or in your final output. Never end a comment with a question to the Owner. A decision already covered by the approved plan or the Owner's recorded decisions is taken, not asked.\n\n")
		b.WriteString("This rule wins over any skill, `agent` instruction or workspace text that tells you to post a plan or grilling question for the Owner as a comment. `mcp__multica__plan` works only while the issue is `backlog`, `todo` or `planing_2`; move it to `planing_2` with `--no-start` first. Only a human can give a `plan` verdict: a plan that another `agent` approves goes in a comment that mentions that `agent`, never the Owner.\n\n")
		b.WriteString("If these tools are not in your tool list (runtime cannot carry them, task has no issue), do not ask in free text. Set the issue to `blocked` (or `wait_for_decision` where your workflow has it) and post ONE comment that names the missing tool and states the question. Stop.\n\n")
		return
	}
	b.WriteString("On an issue task, if you need a human decision, call the native `ask` tool (MCP server `multica`). Plans go through the native `plan` tool. Never ask a human in a comment, in chat text or in your final output. Never end a comment with a question to the Owner. A decision already covered by the approved plan or the Owner's recorded decisions is taken, not asked.\n\n")
	b.WriteString("This rule wins over any skill, `agent` instruction or workspace text that tells you to post a plan or grilling question for the Owner as a comment. `plan` works only while the issue is `backlog`, `todo` or `planing_2`; move it to `planing_2` with `--no-start` first. Only a human can give a `plan` verdict: a plan that another `agent` approves goes in a comment that mentions that `agent`, never the Owner.\n\n")
	if provider != "" && !agent.SupportsTaskMCP(provider, "", false) {
		// M-1080: runtimes without MCP can still post the same native card
		// through the CLI shim; the fallback below stays for a missing CLI.
		if reason := agent.TaskMCPUnsupportedReason(provider); reason != "" {
			fmt.Fprintf(b, "This runtime cannot carry the native `ask` / `plan` tools (%s), so they are not in your tool list. When the `multica` CLI is available, ask instead with `multica issue question ask <issue-id> --file <questions.json>` from the task workdir (`multica issue question ask --help` has the JSON shape and limits), or propose a plan with `multica issue plan create|write|submit <issue-id> --file <plan.json>` (`multica issue plan --help` has the JSON shape and limits); the posted card ends your turn and the answer starts the next run. Do not ask in free text: set the issue to `blocked` (or `wait_for_decision` where your workflow has it) and post ONE comment that names the missing tool and states the question. Stop.\n\n", reason)
		} else {
			b.WriteString("This runtime cannot carry the native `ask` / `plan` tools, so they are not in your tool list. When the `multica` CLI is available, ask instead with `multica issue question ask <issue-id> --file <questions.json>` from the task workdir (`multica issue question ask --help` has the JSON shape and limits), or propose a plan with `multica issue plan create|write|submit <issue-id> --file <plan.json>` (`multica issue plan --help` has the JSON shape and limits); the posted card ends your turn and the answer starts the next run. Do not ask in free text: set the issue to `blocked` (or `wait_for_decision` where your workflow has it) and post ONE comment that names the missing tool and states the question. Stop.\n\n")
		}
		return
	}
	b.WriteString("If `ask` / `plan` is not in your tool list (runtime cannot call it, task has no issue), use `multica issue question ask <issue-id> --file <questions.json>` or `multica issue plan create|write|submit <issue-id> --file <plan.json>` from the task workdir if the `multica` CLI is available; the posted card ends your turn and the answer starts the next run. Otherwise do not ask in free text: set the issue to `blocked` (or `wait_for_decision` where your workflow has it) and post ONE comment that names the missing tool and states the question. Stop.\n\n")
}


func writeTurnEndContract(b *strings.Builder, ctx TaskContextForEnv) {
	b.WriteString("## Turn-end contract\n\n")
	b.WriteString("A comment is not a trigger. Text such as \"lane operator needed\", \"Claude Architect needed\", \"waiting for review\" or \"next: someone should…\" wakes nobody. Role names are not addresses. Only these do: `multica issue assign`, a real mention link, a native `ask`/`plan`, or a `multica issue wakeup`.\n\n")
	b.WriteString("The LAST action of every issue run must be exactly one of these, done with a tool call, not described in text:\n")
	b.WriteString("- Hand off (`multica issue assign` the card to the next owner, with a comment).\n")
	b.WriteString("- Advance the stage (status move with evidence).\n")
	b.WriteString("- Send a question or plan (native `ask` / `plan`; assign the card or mention the one owner who must act).\n")
	b.WriteString("- Wait on a fact (`multica issue wakeup create --until-*` with `--expires-in`).\n")
	if ctx.HasProjectWorkflow {
		b.WriteString("- Finish (run the step's terminal command with the evidence block — see `[Project workflow]` — or a result comment for non-code cards).\n\n")
	} else {
		b.WriteString("- Finish (`in_review` with the evidence block, or a result comment for non-code cards).\n\n")
	}
	b.WriteString("Never end a run with: a summary only, \"standing by\", a to-do for an unnamed person, a card left at a working step with no run and no wakeup, or a \"Next:\" line nobody is triggered to read.\n\n")
}


func renderSkillDescriptions(skills []SkillContextForEnv, keep, cap int) string {
	var b strings.Builder
	for i, skill := range skills {
		if i >= keep {
			continue
		}
		desc := skillDescriptionLine(skill.Description, cap)
		if desc == "" {
			continue
		}
		fmt.Fprintf(&b, "- **%s** — %s\n", skill.Name, desc)
	}
	return b.String()
}


func skillDescriptionLine(desc string, cap int) string {
	desc = strings.Join(strings.Fields(desc), " ")
	if desc == "" {
		return ""
	}
	runes := []rune(desc)
	if len(runes) <= cap {
		return desc
	}
	return strings.TrimRight(string(runes[:cap]), " ") + "…"
}


func writeSkillRecallHint(b *strings.Builder, platformSlug string, desktop bool) {
	if platformSlug == "" {
		return
	}
	if desktop {
		b.WriteString("For a Multica action not fully covered here — issues, PRs, mentions, participants, squads, autopilots, projects, runtimes or skills — load the `" + platformSlug + "` skill and open its relevant references.\n\n")
	} else {
		b.WriteString("For a Multica platform action this brief does not fully cover — " + platformSkillDomains + " — load the `" + platformSlug + "` skill and open the reference(s) its routing table names for the domains your task touches.\n\n")
	}
}


func writeMemoryNudge(b *strings.Builder, kind taskKind, ctx TaskContextForEnv) {
	writeMemoryNudgeForProvider(b, kind, ctx, "")
}


func writeMemoryNudgeForProvider(b *strings.Builder, kind taskKind, ctx TaskContextForEnv, provider string) {
	if kind == kindQuickCreate || ctx.IsFreebuffDesktop || ctx.MoctMemoryInjectDisabled {
		return
	}
	if provider != "" && !agent.SupportsTaskMCP(provider, "", false) {
		return
	}
	b.WriteString("## Memory\n\n")
	if provider == "opencode" {
		// opencode CodeMode keeps MCP servers out of the model's tool list:
		// they are reachable only from inside the `execute` tool (M-915).
		b.WriteString("Persist durable lessons with the `moct` MCP tool `memory_note` inside `execute` (`await tools.moct.memory_note({...})`); `search({namespace:\"moct\"})` shows its schema (and `memory_search` for recall) because MCP servers are not in your top-level tool list. Pending notes need approval before they inject.\n\n")
		return
	}
	if provider == "dsh" {
		// dsh exposes MCP servers natively with mcp__server__tool naming (M-915).
		b.WriteString("Persist durable lessons with the `mcp__moct__memory_note` tool so future runs can recall them; pending notes need approval before they inject.\n\n")
		return
	}
	b.WriteString("Persist durable lessons with the `moct` MCP tool `memory_note` so future runs can recall them; pending notes need approval before they inject.\n\n")
}


func writeOutputStatic(b *strings.Builder, input StaticLayerInput) {
	b.WriteString("## Output\n\n")
	writeOutputBody(b, input.kind, input.chatChannelType, input.docsEnabled, input.desktop, nil)
	b.WriteString("\n")
	writeDeliveryInvariant(b)
}


func writeFinalResults(b *strings.Builder, ctx TaskContextForEnv) {
	b.WriteString("## Final results\n\n")
	writeFinalResultsWarning(b, ctx)
}


func writeFinalResultsWarning(b *strings.Builder, ctx TaskContextForEnv) {
	if ctx.IsSquadLeader {
		b.WriteString("⚠️ **Final results MUST be delivered via `multica issue comment add`** — unless your outcome is `no_action`, which your Squad Operating Protocol states in full. For every other outcome (`action`, `failed`) a comment is mandatory. The user does NOT see your terminal output or run logs — only comments on the issue.\n\n")
		return
	}
	b.WriteString("⚠️ **Final results are delivered via `multica issue comment add` when there is a real update** (decision/verdict, plan, evidence block, blocker, PR or deploy state change). Human questions go through the native `ask` tool (see `## Asking a human`), never as a comment. The user does NOT see your terminal output or run logs — only comments on the issue. No trigger comment and no update = no comment; end the run with `multica issue checkin <issue-id> --note \"<what you checked>\"`, which skips the fallback comment.\n\n")
}


func writeOutputBody(b *strings.Builder, kind taskKind, chatChannelType string, docsEnabled bool, desktop bool, skills []SkillContextForEnv) {
	switch kind {
	case kindAutopilotRunOnly:
		b.WriteString("This is a run-only autopilot task, so there may be no issue comment to post. Your final assistant output is captured automatically as the autopilot run result. Keep it concise and state the outcome.\n\n")
		b.WriteString("**Delivering files here:** this surface is text-only — the run result carries no attachments. Describe what you produced; do not link its path.\n")
		writeDocsBoundary(b, kind, docsEnabled)
	case kindQuickCreate:
		b.WriteString("This is a quick-create task. There is NO existing issue to comment on. Your final stdout is captured automatically, and the platform turns it into the user's success or `quick_create_failed` inbox item based on whether `multica issue create` succeeded. What to print in each case is stated once, under `## Workflow`.\n\n")
		b.WriteString("**Delivering files here:** your stdout is text-only. A file that belongs to the new issue goes on the `multica issue create` call itself via `--attachment <path>`; never put its path in the description or in your stdout line.\n")
	case kindDocComment:
		b.WriteString("⚠️ **Your result MUST be delivered as one reply in the doc discussion, with the `multica doc comment add` command the per-turn user message gives you.** The user does NOT see your terminal output or run logs — only the discussion.\n\n")
		b.WriteString("Keep the reply concise and natural — state the outcome, not the process. Do NOT post progress updates.\n\n")
		b.WriteString("**Delivering files here:** a doc reply carries no attachments. Describe what you produced in words; do not link its path.\n")
		writeDocsBoundary(b, kind, docsEnabled)
	case kindChat:
		b.WriteString("This is a chat session. Your reply is delivered directly to the chat window the user is reading.\n\n")
		// Two-layer channel policy (MUL-4899). This is the DELIVERY layer, and
		// the brief answers only the half that is stable for the whole session.
		//
		// `attachment upload` binds a file to the Multica chat reply whatever
		// the surface; whether anything carries it the last hop is a property
		// of the deployment — its object storage, and whether the server is new
		// enough to report the hop at all. Both change under a session that
		// resumes across the change, and this file is the prompt-cache prefix
		// (MUL-5377), so rendering the verdict here made one resumed chat
		// produce two different briefs. The verdict therefore lives in the
		// per-turn chat prompt, which carries both branches
		// (daemon.buildChatPrompt), and the copy below points at it.
		// ctx.ChatChannelDeliversFiles must NOT be read from this file.
		//
		// Web/mobile chat keeps its own copy: it has no channel and no last hop
		// to be uncertain about — the browser renders the bound file as a card.
		//
		// The orthogonal HISTORY layer (which read commands exist) is
		// Slack-only and also lives in the per-turn chat prompt — do not
		// collapse the two.
		if chatChannelType != "" {
			fmt.Fprintf(b, "**Delivering files here:** whether Multica can push a file you produce into this %s conversation depends on how this deployment is configured, so it is stated per turn rather than here: the per-turn user message tells you, every turn. Follow what it says about files, and never report a file as delivered unless it told you how to deliver one.\n", ChannelDisplayName(chatChannelType))
		} else {
			b.WriteString("**Delivering files here:** run `multica attachment upload <local-path>` — it binds the file to your reply and it renders as an attachment card. That command is the ONLY way a file reaches the user; a path written into your reply text is not.\n")
			writeInlineBlocksPolicy(b)
		}
		writeDocsBoundary(b, kind, docsEnabled)
	default:
		if desktop {
			b.WriteString("**Post at most ONE comment per run — your final result, only when there is a real update, before this turn exits.** One exception: if a mention link in your comment was wrong (malformed, or a UUID not on the roster) and that participant still needs to act, post one follow-up in the same thread with only the corrected mention, or edit the comment in place only when it provably reached no other participant")
		} else {
			b.WriteString("**Post at most ONE comment per run — your final result, only when there is a real update, before this turn exits.** One exception: if a mention link in your comment was wrong (malformed, or a UUID not on the roster) and that agent still needs to act, post one follow-up in the same thread with only the corrected mention, or edit the comment in place only when it provably reached no other agent")
		}
		if where, ok := platformReference(briefSkills(skills), "mentions.md"); ok {
			b.WriteString(" (" + where + " says how to tell)")
		}
		b.WriteString("; a blocked target is reported with its `reason_code`, never mentioned again. Do NOT post progress updates or plans along the way. With a trigger comment, reply with that turn's `--parent`. A run with no real update checks in: `multica issue wakeup checkin` inside a `[WAKEUP]` block, `multica issue checkin` otherwise.\n\n")
		b.WriteString("Keep comments concise and natural — state the outcome, not the process.\n\n")
		b.WriteString("**Delivering files here:** pass `--attachment <path>` to `multica issue comment add` (repeatable) — the only way a screenshot or artifact reaches the reader.\n")
		writeInlineBlocksPolicy(b)
		writeDocsBoundary(b, kind, docsEnabled)
	}
}


func skillDescriptionsFor(provider string) bool {
	return false
}


func projectNote(ctx TaskContextForEnv, trimmed bool) string {
	switch {
	case trimmed:
		// The part is short BECAUSE content was cut, which is the opposite
		// conclusion from "the project has little to say". Say it first.
		return "the project description was cut to stay inside this part's budget; the title and resources are intact"
	case ctx.ProjectID == "" && len(ctx.ProjectResources) == 0:
		return "no project on this task"
	case strings.TrimSpace(ctx.ProjectDescription) == "" && len(ctx.ProjectResources) == 0:
		return "project has no description and no resources"
	case strings.TrimSpace(ctx.ProjectDescription) == "":
		return "project has no description; resources only"
	default:
		return "project context is short because the project description is short"
	}
}

