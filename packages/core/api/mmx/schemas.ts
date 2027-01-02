import { z } from "zod";
import type {
  IssueAskPlan,
  PlanRevisionSection,
  PlanSectionVersion,
} from "../../issues/ask-plan";
import type {
  ModelTier,
  ModelTierMember,
  RoleCompositionPreview,
} from "../../types";
import type { AgentRoleRoute } from "./role-route-types";
import type { CloudRuntimeNode } from "../../runtimes/cloud-runtime";

// Inline field bundles spliced into upstream schemas in `../schemas.ts` so
// upstream definitions stay compact and conflict-free.

// M-683: read-time tier/model stamp of a run (ChatMessage & ChatPendingTask).
export const mmxTierStampFields = {
  tier_id: z.string().nullish().catch(undefined),
  tier_name: z.string().nullish().catch(undefined),
  model_override: z.string().nullish().catch(undefined),
  runtime_id: z.string().nullish().catch(undefined),
};

// M-683: read-time tier/model stamp of a comment/timeline entry's source run.
export const mmxSourceTierStampFields = {
  source_tier_id: z.string().nullable().optional().catch(undefined),
  source_tier_name: z.string().nullable().optional().catch(undefined),
  source_model_override: z.string().nullable().optional().catch(undefined),
  source_runtime_id: z.string().nullable().optional().catch(undefined),
};

export const mmxFeedbackResponseFields = {
  issue_id: z.string().optional(),
  issue_identifier: z.string().optional(),
  triage_status: z.string().optional(),
};

export const mmxStoredAgentDraftFields = {
  account_mode: z.string().catch(""),
  account_id: z.string().catch(""),
};

export const FailoverHopSchema = z.object({
  task_id: z.string().optional(),
  tier_id: z.string().optional(),
  tier_name: z.string().optional(),
  runtime_id: z.string().optional(),
  reason: z.string().optional(),
  attempt: z.number().optional(),
});

export const mmxAgentTaskFields = {
  steer_queue_capable: z.boolean().optional().catch(undefined),
  tier_id: z.string().optional(),
  tier_explicit: z.boolean().optional(),
  tier_parked: z.boolean().optional(),
  // M-660: the run's tier name at read time and the model it was stamped
  // with. Both are display-only; a missing value degrades the run name to
  // the cached tier / model / id prefix, never the whole row.
  tier_name: z.string().optional().catch(undefined),
  model_override: z.string().optional().catch(undefined),
  // M-919 auto-tier failover chain. Individually optional so a partially
  // upgraded server never erases a whole execution-log row.
  failover_root_task_id: z.string().optional().catch(undefined),
  failover_of_task_id: z.string().optional().catch(undefined),
  failover_superseded_by_task_id: z.string().optional().catch(undefined),
  failover_attempt: z.number().optional().catch(undefined),
  failover_max_attempts: z.number().optional().catch(undefined),
  failover_from: FailoverHopSchema.optional().catch(undefined),
  failover_history: z.array(FailoverHopSchema).optional().catch(undefined),
  // M-423 quality signals read by TierBadge. They were stored but never
  // serialized before M-660, which left the badge's fallback/unverified
  // states dead on the wire.
  tier_quality_fallback: z.boolean().optional().catch(undefined),
  tier_quality_unverified: z.boolean().optional().catch(undefined),
  // Base URL of the dsh web app whose sidebar lists this run's session;
  // set only for dsh-runtime tasks (dsh session store owns the transcript).
  dsh_session_url: z.string().optional().catch(undefined),
};

export const IssueDecisionRecordSchema = z.object({
  id: z.string(), issue_id: z.string(), comment_id: z.string(),
  decided: z.string(), rationale: z.string(),
  supersedes_id: z.string().nullable(), superseded_by_id: z.string().nullable(),
  source_kind: z.string(), actor_id: z.string(), created_at: z.string(),
  problem: z.string().optional().default(""),
  problem_comment_id: z.string().nullable().optional().default(null),
  scope: z.enum(["issue", "project"]).optional().default("issue"),
  project_id: z.string().nullable().optional().default(null),
}).loose();
export const IssueDecisionRecordsSchema = z.array(IssueDecisionRecordSchema);

// M-907: the latest visible run's tier stamp on list / board / inbox rows.
// Additive display metadata: every field degrades independently so one
// malformed value costs the row its badge, never the row itself (a malformed
// stamp must not blank the whole list via parseWithFallback). Absent when
// the issue has no visible run, or the latest run is a legacy single-runtime
// (untiered, unstamped) run.
export const IssueLatestRunStampSchema = z.object({
  tier_id: z.string().nullish().catch(undefined),
  tier_explicit: z.boolean().nullish().catch(undefined),
  tier_parked: z.boolean().nullish().catch(undefined),
  tier_name: z.string().nullish().catch(undefined),
  model_override: z.string().nullish().catch(undefined),
  runtime_id: z.string().nullish().catch(undefined),
  failover_from: z.object({
    tier_id: z.string().nullish().catch(undefined),
    tier_name: z.string().nullish().catch(undefined),
    runtime_id: z.string().nullish().catch(undefined),
    reason: z.string().nullish().catch(undefined),
  }).loose().nullish().catch(undefined),
}).loose();

export const CloudRuntimeNodeSchema = z.object({
  id: z.string(),
  owner_id: z.string(),
  instance_id: z.string(),
  region: z.string(),
  instance_type: z.string(),
  image_id: z.string(),
  subnet_id: z.string(),
  name: z.string(),
  status: z.string(),
  tags: z.record(z.string(), z.string()).default({}),
  metadata: z.record(z.string(), z.unknown()).default({}),
  created_at: z.string(),
  updated_at: z.string(),
}).loose();

export const CloudRuntimeNodeListSchema = z.array(CloudRuntimeNodeSchema);

export const EMPTY_CLOUD_RUNTIME_NODE_LIST: CloudRuntimeNode[] = [];

export const EMPTY_CLOUD_RUNTIME_NODE: CloudRuntimeNode = {
  id: "",
  owner_id: "",
  instance_id: "",
  region: "",
  instance_type: "",
  image_id: "",
  subnet_id: "",
  name: "",
  status: "",
  tags: {},
  metadata: {},
  created_at: "",
  updated_at: "",
};

// Freebuff account schemas — the accounts a Freebuff runtime holds
// (`/api/runtimes/:id/freebuff`).
//
// The status block is the daemon's own report: the open session slot, the
// per-model price and the credit. It is kept lenient on purpose — the daemon
// owns that shape, and a field this UI does not know about must not cost the
// fields it does.

const FreebuffCreditSchema = z
  .object({
    balance: z.number().nullish().catch(null),
    dailyLimit: z.number().nullish().catch(null),
    dailySpent: z.number().nullish().catch(null),
    dailyRemaining: z.number().nullish().catch(null),
    dailyResetAt: z.string().nullish().catch(null),
    walletBalance: z.number().nullish().catch(null),
  })
  .loose();

const FreebuffStatusSchema = z
  .object({
    status: z.string().nullish().catch(null),
    instanceId: z.string().nullish().catch(null),
    model: z.string().nullish().catch(null),
    accessTier: z.string().nullish().catch(null),
    admittedAt: z.string().nullish().catch(null),
    expiresAt: z.string().nullish().catch(null),
    remainingMs: z.number().nullish().catch(null),
    message: z.string().nullish().catch(null),
    credit: FreebuffCreditSchema.nullish().catch(null),
    // The price of a model is Freebucks per hour of session. The account
    // host has been seen to report it as a number and as an object, so the
    // value stays unknown and the UI formats whatever it gets.
    prices: z.record(z.string(), z.unknown()).nullish().catch(null),
  })
  .loose();

export const FreebuffAccountSchema = z
  .object({
    id: z.string().catch(""),
    label: z.string().nullish().catch(null),
    // An unknown state renders as "not signed in" rather than failing the list.
    state: z.string().catch(""),
    login_url: z.string().nullish().catch(null),
    expires_at: z.string().nullish().catch(null),
    error: z.string().nullish().catch(null),
    status: FreebuffStatusSchema.nullish().catch(null),
    requested_at: z.string().nullish().catch(null),
    updated_at: z.string().nullish().catch(null),
  })
  .loose();

export const FreebuffAccountsSchema = z
  .object({
    accounts: z.array(FreebuffAccountSchema).catch([]),
    default_account_id: z.string().nullish().catch(null),
    updated_at: z.string().nullish().catch(null),
  })
  .loose();

const RuntimeHourlyActivitySchema = z.object({
  hour: z.number().default(0),
  count: z.number().default(0),
}).loose();

export const RuntimeHourlyActivityListSchema = z.array(RuntimeHourlyActivitySchema);

// Structured agent questions (M-81). Options and status are the only fields the
// card's behaviour depends on, so they are the only ones required: a question
// missing its header still renders as its prompt, while an unparsed row would
// hide a decision the run is waiting on.
export const QuestionSchema = z.object({
  id: z.string(),
  group_id: z.string(),
  issue_id: z.string().optional(),
  task_id: z.string().optional(),
  tool_call_id: z.string().optional(),
  asked_by_agent_id: z.string().optional(),
  addressee_type: z.enum(["member", "agent"]).optional(),
  addressee_id: z.string().optional(),
  header: z.string().default(""),
  prompt: z.string(),
  options: z
    .array(z.object({ label: z.string(), description: z.string().optional() }).loose())
    .default([]),
  multi_select: z.boolean().default(false),
  status: z.enum(["open", "answered", "expired"]),
  answer: z.string().optional(),
  answered_by_type: z.enum(["member", "agent"]).optional(),
  answered_by_id: z.string().optional(),
  answered_at: z.string().optional(),
  expires_at: z.string(),
  created_at: z.string(),
}).loose();

export const QuestionListSchema = z.array(QuestionSchema);

const MemoryToolCallSchema = z.object({
  seq: z.number().catch(0),
  call_id: z.string().optional(),
  tool: z.string().catch(""),
  name: z.string().catch(""),
  arguments: z.unknown().optional(),
  has_result: z.boolean().catch(false),
  result: z.string().optional(),
  result_truncated: z.boolean().optional(),
  error: z.string().optional(),
}).loose();

const MemoryBlockRecordSchema = z.object({
  backend: z.string().catch(""),
  block: z.string().optional(),
  bytes: z.number().catch(0),
  tokens: z.number().catch(0),
  latency_ms: z.number().catch(0),
  error: z.string().optional(),
  note: z.string().optional(),
}).loose();

export const MemoryCompareMarkSchema = z.object({
  task_id: z.string().catch(""),
  choice: z.string().catch(""),
  marked_by_type: z.string().catch(""),
  primary_bytes: z.number().catch(0),
  primary_latency_ms: z.number().catch(0),
  shadow_bytes: z.number().catch(0),
  shadow_latency_ms: z.number().catch(0),
  marked_at: z.string().catch(""),
}).loose();

// M-616: the workspace aggregate the compare panel reads.
const MemoryVoteCountsSchema = z.object({
  moct: z.number().catch(0),
  powercontext: z.number().catch(0),
  neither: z.number().catch(0),
}).loose();

export const WorkspaceMemoryComparisonSchema = z.object({
  workspace_id: z.string().catch(""),
  marked: z.number().catch(0),
  votes: MemoryVoteCountsSchema.catch({ moct: 0, powercontext: 0, neither: 0 }),
  preference_pct: MemoryVoteCountsSchema.catch({ moct: 0, powercontext: 0, neither: 0 }),
  backends: z.array(z.object({
    backend: z.string().catch(""),
    bytes: z.number().catch(0),
    latency_ms: z.number().catch(0),
  }).loose()).catch([]),
}).loose();

export const TaskMemoryReportSchema = z.object({
  task_id: z.string().catch(""),
  workspace_id: z.string().catch(""),
  memory: z.object({
    part: z.literal("memory"),
    note: z.string().optional(),
    entries: z.array(z.object({
      id: z.string().catch(""),
      type: z.string().catch(""),
      title: z.string().catch(""),
      body: z.string().catch(""),
    }).loose()).catch([]),
    // M-616: the injected side as the daemon measured it, and the second
    // backend's block read beside it. Both absent on an older daemon, which
    // is what keeps the compare panel from claiming a comparison it lacks.
    backend: z.string().optional(),
    block: z.string().optional(),
    bytes: z.number().optional(),
    tokens: z.number().optional(),
    latency_ms: z.number().optional(),
    shadow: MemoryBlockRecordSchema.nullish().transform((value) => value ?? null),
  }).loose().nullable().catch(null),
  mark: MemoryCompareMarkSchema.nullish().optional().transform((value) => value ?? null),
  // Absent on servers before M-132 E3; the report then shows "unavailable".
  memory_tools: z.object({
    available: z.boolean().catch(false),
    calls: z.array(MemoryToolCallSchema).catch([]),
  }).loose().optional(),
}).loose();

// S1-A1 (M-118) ask/plan — the island read `GET /issues/{id}/ask-plan`.
//
// Same leniency contract as the inbox rows above: every object is loose, so a
// field the server grows later cannot blank the panel; the fields the panel
// actually branches on are enforced. `questions` and `sections` are stored
// tool-contract JSONB written verbatim by the agent, which is why their inner
// keys are checked strictly — the server re-reads them with the same shapes
// (`service/askplan.go:455`, `:475`).
//
// The annotation is load-bearing: `parseWithFallback` casts, so annotating the
// schema is what makes typecheck catch a drift between this and
// `IssueAskPlan`.

export const AskPlanSectionSchema = z
  .object({
    sectionId: z.string(),
    heading: z.string(),
    markdown: z.string(),
  })
  .loose();

export const AskPlanQuestionSchema = z
  .object({
    prompt: z.string(),
    multiple: z.boolean(),
    // Always an array in stored JSON: `validateAskRequest` refuses a card
    // outside 2-4 options, and Go marshals an omitted slice as null — hence
    // the catch, so a legacy null degrades to "options the form cannot show"
    // instead of dropping the card.
    options: z
      .array(z.object({ label: z.string(), description: z.string().optional() }).loose())
      .catch([]),
  })
  .loose();

export const AskPlanQuestionCardSchema = z
  .object({
    id: z.string(),
    issue_id: z.string(),
    task_id: z.string(),
    agent_id: z.string(),
    status: z.string(),
    context: z.string().nullish(),
    questions: z.array(AskPlanQuestionSchema),
    answers: z
      .array(z.object({ selected: z.array(z.number()), text: z.string() }).loose())
      .optional(),
  })
  .loose();

// M-275: one anchored comment on a plan. Every anchor field defaults instead
// of failing the parse: a plan page that lost its comments would hide a review
// that is still waiting, which is worse than a comment rendered without its
// quote.
export const PlanCommentSchema = z
  .object({
    id: z.string(),
    plan_id: z.string(),
    section_id: z.string().catch(""),
    quote: z.string().catch(""),
    body: z.string(),
    parent_comment_id: z.string().nullish(),
    author_user_id: z.string().catch(""),
    resolved_at: z.string().nullish(),
    resolved_by: z.string().nullish(),
    delivered_at: z.string().nullish(),
    delivered_verdict: z.string().nullish(),
    // M-348: the revision the comment was made on. Nullish = predates the
    // label, so an unknown revision parses to no badge instead of failing.
    revision: z.number().nullish(),
    created_at: z.string().catch(""),
  })
  .loose();

export const AgentPlanSchema = z
  .object({
    id: z.string(),
    issue_id: z.string(),
    task_id: z.string(),
    title: z.string(),
    status: z.string(),
    revision: z.number(),
    submitted_revision: z.number().optional(),
    sections: z.array(AskPlanSectionSchema),
    approved_by: z.string().nullish(),
    comments: z.array(PlanCommentSchema).optional(),
  })
  .loose();

// M-275: one row of a section's history (`GET .../sections/{id}/history`).
export const PlanSectionVersionSchema = z
  .object({
    id: z.string(),
    section_id: z.string(),
    revision: z.number(),
    heading: z.string().catch(""),
    markdown: z.string().catch(""),
    writer_type: z.string().catch("agent"),
    writer_id: z.string().nullish(),
    created_at: z.string().catch(""),
  })
  .loose();

export const PlanSectionHistorySchema: z.ZodType<{
  section_id: string;
  revision: number;
  versions: PlanSectionVersion[];
}> = z
  .object({
    section_id: z.string(),
    revision: z.number().catch(0),
    versions: z.array(PlanSectionVersionSchema).catch([]),
  })
  .loose();

// M-348: an older plan revision (`GET .../revisions/{revision}`).
export const PlanRevisionSectionSchema = z
  .object({
    section_id: z.string(),
    heading: z.string().catch(""),
    markdown: z.string().catch(""),
    available: z.boolean().catch(true),
  })
  .loose();

export const PlanRevisionReadSchema: z.ZodType<{
  plan_id: string;
  revision: number;
  current: number;
  status: string;
  sections: PlanRevisionSection[];
}> = z
  .object({
    plan_id: z.string(),
    revision: z.number(),
    current: z.number().catch(0),
    status: z.string().catch(""),
    sections: z.array(PlanRevisionSectionSchema).catch([]),
  })
  .loose();

export const IssueAskPlanSchema: z.ZodType<IssueAskPlan> = z
  .object({
    question_cards: z.array(AskPlanQuestionCardSchema),
    plan: AgentPlanSchema.nullish(),
  })
  .loose();

// Model tiers (M-350). `cost` is a plain decimal string on the wire; a
// backend number parses through String(). `runtime_id` omits when unbound.
export const ModelTierSchema = z.object({
  id: z.string().default(""),
  workspace_id: z.string().default(""),
  name: z.string().default(""),
  idx: z.number().int().default(99),
  runtime_id: z.string().optional(),
  provider: z.string().default(""),
  model: z.string().default(""),
  thinking_level: z.string().optional(),
  service_tier: z.string().optional(),
  cost: z.string().optional(),
  // M-446: explicit null reads back as unknown (undefined here); a number
  // (including 0) is a measured value. Omitted stays unknown.
  quality: z.number().int().nullish(),
  // M-1330: Auto floor suggestion + empirical quality (additive).
  suggested_min_difficulty: z.number().int().min(0).max(5).optional(),
  empirical_quality: z.number().int().nullish(),
  empirical_runs: z.number().int().nonnegative().optional(),
  provider_slots: z.number().int().default(1),
  enabled: z.boolean().default(true),
  // M-423: defaulted so older backends keep parsing; UI treats missing
  // roles as unconfigured (legacy).
  roles: z.array(z.string()).default([]),
  // M-550: additive so clients remain compatible with older backends.
  role_settings: z.array(z.object({
    role: z.string().default(""),
    auto_pick: z.boolean().default(true),
    idx: z.number().int().default(0),
    // M-888/M-1330: 0 = Auto (quality/cost-derived); older backends omit it,
    // so a missing value defaults to 0.
    min_difficulty: z.number().int().min(0).max(5).default(0),
  })).optional(),
  // M-497: position inside the requested role's list. Present only on
  // role-filtered (?role=) reads and role reorder responses.
  role_idx: z.number().int().optional(),
  manual_only: z.boolean().default(false),
  // M-481: the profile's scheduling choices. Older backends omit them, so the
  // defaults keep the list rendering; `auto_pick` mirrors `NOT manual_only`.
  auto_pick: z.boolean().optional(),
  quota_kind: z.string().default("none"),
  quota_kinds: z.array(z.string()).default([]),
  is_free: z.boolean().default(true),
  ctx_max_tokens: z.number().int().default(280000),
  compact_at_pct: z.number().int().default(75),
  // M-1008: explicit session resume ceiling; null/absent = unset.
  context_ceiling_tokens: z.number().int().nullable().optional().default(null),
  // M-800: per-tier CLI args merged after the agent's own custom_args at
  // claim time (antigravity only). Additive so older backends keep parsing.
  custom_args: z.array(z.string()).default([]),
  // M-959: session cost regime. Older backends omit both; defaults keep
  // the editor on token pricing with no parameters.
  cost_model: z.string().default("token_quota"),
  cost_config: z.record(z.string(), z.number()).default({}),
  // M-352: set only while a provider-refusal cooldown keeps the tier out of
  // the resolver's idx order.
  cooldown_until: z.string().optional(),
  created_at: z.string().default(""),
  updated_at: z.string().default(""),
});

export const ModelTierListSchema = z.array(ModelTierSchema);

// Tier members (M-481). `runtime_id` and `cooldown_until` omit when unset.
export const ModelTierMemberSchema = z.object({
  id: z.string().default(""),
  tier_id: z.string().default(""),
  position: z.number().int().default(0),
  provider: z.string().default(""),
  model: z.string().default(""),
  thinking_level: z.string().optional(),
  runtime_id: z.string().optional(),
  provider_slots: z.number().int().default(1),
  resume_concurrency: z.number().int().nonnegative().default(0),
  cooldown_until: z.string().optional(),
  enabled: z.boolean().default(true),
  created_at: z.string().default(""),
  updated_at: z.string().default(""),
});

export const ModelTierMemberListSchema = z.array(ModelTierMemberSchema);

// Workspace role registry (M-497, Owner Q4): free workspace-defined keys.
export const TierRoleSchema = z.object({
  key: z.string().default(""),
  position: z.number().int().default(0),
});

export const TierRoleListSchema = z.array(TierRoleSchema);

// Role composition preview (M-499 slice 4): read-only inherited view for an
// Agent implementing a Role. Field names match the backend JSON tags in
// server/internal/handler/agent_role_preview.go exactly.
export const RolePreviewSkillSchema = z.object({
  id: z.string().default(""),
  name: z.string().default(""),
  description: z.string().default(""),
  source: z.string().default("agent"),
});

export const RoleCompositionPreviewSchema = z.object({
  agent_id: z.string().default(""),
  role_id: z.string().nullable().optional(),
  role_name: z.string().default(""),
  instructions: z.string().default(""),
  role_instructions: z.string().default(""),
  agent_instructions: z.string().default(""),
  skills: z.array(RolePreviewSkillSchema).default([]),
});

export const EMPTY_ROLE_COMPOSITION_PREVIEW: RoleCompositionPreview = {
  agent_id: "",
  role_name: "",
  instructions: "",
  role_instructions: "",
  agent_instructions: "",
  skills: [],
};

// Read-only Role route snapshot (M-1284): the agent tooltip reads the Role's
// tier, resolved runtime and model from here when no run context is passed.
export const AgentRoleRouteMemberSchema = z.object({
  runtime_id: z.string().nullable().optional(),
  runtime_name: z.string().optional(),
  runtime_status: z.string().default("unknown"),
  runtime_last_seen_at: z.string().nullable().optional(),
  cooldown_until: z.string().nullable().optional(),
  free_slots: z.number().default(0),
});

export const AgentRoleRouteTierSchema = z.object({
  tier_id: z.string().optional(),
  name: z.string().default(""),
  model: z.string().optional(),
  enabled: z.boolean().default(false),
  manual_only: z.boolean().default(false),
  cooldown_until: z.string().nullable().optional(),
  members: z.array(AgentRoleRouteMemberSchema).default([]),
});

export const AgentRoleRouteSchema = z.object({
  flag_on: z.boolean().default(false),
  tiers: z.array(AgentRoleRouteTierSchema).default([]),
});

export const EMPTY_AGENT_ROLE_ROUTE: AgentRoleRoute = {
  flag_on: false,
  tiers: [],
};

export const EMPTY_MODEL_TIER_MEMBER: ModelTierMember = {
  id: "",
  tier_id: "",
  position: 0,
  provider: "",
  model: "",
  provider_slots: 1,
  resume_concurrency: 0,
  enabled: true,
  created_at: "",
  updated_at: "",
};

export const AgentPresetSchema = z.object({
  id: z.string().default(""),
  workspace_id: z.string().default(""),
  name: z.string().default(""),
  agent_id: z.string().default(""),
  agent_name: z.string().default(""),
  tier_id: z.string().default(""),
  tier_name: z.string().default(""),
  tier_enabled: z.boolean().default(false),
});
export const AgentPresetListSchema = z.array(AgentPresetSchema);

export const EMPTY_MODEL_TIER: ModelTier = {
  id: "",
  workspace_id: "",
  name: "",
  idx: 99,
  provider: "",
  model: "",
  provider_slots: 1,
  enabled: true,
  roles: [],
  manual_only: false,
  auto_pick: true,
  quota_kind: "none",
  quota_kinds: [],
  is_free: true,
  ctx_max_tokens: 280000,
  compact_at_pct: 75,
  context_ceiling_tokens: null,
  cost_model: "token_quota",
  cost_config: {},
  custom_args: [],
  created_at: "",
  updated_at: "",
};

export const WorkspaceAccountSchema = z.object({
  id: z.string(),
  workspace_id: z.string(),
  provider: z.string().catch("freebuff-desktop"),
  label: z.string().catch(""),
  endpoint: z.string().optional(),
  enabled: z.boolean().catch(false),
  credential_ref: z.string().optional(),
  state: z.string().optional(),
  login_url: z.string().optional(),
  expires_at: z.string().optional(),
  error: z.string().optional(),
  status: z.unknown().optional(),
  daemon_account_id: z.string().optional(),
  runtime_id: z.string().optional(),
  engine_version: z.string().nullish().catch(null),
  installed_versions: z.array(z.object({
    version: z.string(),
    commit: z.string().nullish().catch(null),
  }).passthrough()).nullish().catch(null),
  created_at: z.string().catch(""),
  updated_at: z.string().catch(""),
}).passthrough().transform((account) => {
  const {
    workspace_id,
    credential_ref,
    login_url,
    expires_at,
    daemon_account_id,
    runtime_id,
    engine_version,
    installed_versions,
    created_at,
    updated_at,
    ...rest
  } = account;
  return {
    ...rest,
    workspaceId: workspace_id,
    credentialRef: credential_ref,
    loginUrl: login_url,
    expiresAt: expires_at,
    daemonAccountId: daemon_account_id,
    runtimeId: runtime_id,
    engineVersion: engine_version,
    installedVersions: installed_versions,
    createdAt: created_at,
    updatedAt: updated_at,
  };
});
export const WorkspaceAccountListSchema = z.object({
  accounts: z.array(WorkspaceAccountSchema).catch([]),
}).passthrough();

// Task insights endpoint (GET /api/tasks/:taskId/insights) — telemetry rows
// and a computed summary for the trajectory/context visualization tabs.
const TelemetryEntrySchema = z.object({
  seq: z.number().catch(0),
  step_index: z.number().catch(0),
  event_kind: z.string().catch(""),
  model: z.string().catch(""),
  input_tokens: z.number().catch(0),
  output_tokens: z.number().catch(0),
  cache_read_tokens: z.number().catch(0),
  cache_write_tokens: z.number().catch(0),
  context_tokens: z.number().catch(0),
  duration_ms: z.number().catch(0),
  metadata: z.unknown().catch({}),
}).loose();

const TaskInsightsSummarySchema = z.object({
  total_steps: z.number().catch(0),
  total_input_tokens: z.number().catch(0),
  total_output_tokens: z.number().catch(0),
  total_cache_read_tokens: z.number().catch(0),
  total_cache_write_tokens: z.number().catch(0),
  max_context_tokens: z.number().catch(0),
  models_used: z.array(z.string()).catch([]),
  compaction_count: z.number().catch(0),
}).loose();

/**
 * Factory avoids a circular runtime dependency on `ContextReceiptSchema` and
 * `TaskUsageSchema`, which stay private inside `../schemas.ts`.
 */
export function createTaskInsightsResponseSchema<
  TReceipt extends z.ZodTypeAny,
  TUsage extends z.ZodTypeAny,
>(contextReceiptSchema: TReceipt, taskUsageSchema: TUsage) {
  return z.object({
    fidelity: z.enum(["tier2_step_usage", "tier1_estimated"]).catch("tier1_estimated"),
    telemetry: z.array(TelemetryEntrySchema).catch([]),
    summary: TaskInsightsSummarySchema.catch({
      total_steps: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_read_tokens: 0,
      total_cache_write_tokens: 0,
      max_context_tokens: 0,
      models_used: [],
      compaction_count: 0,
    }),
    receipt: contextReceiptSchema.nullable().optional().catch(undefined),
    usage: z.array(taskUsageSchema).optional().catch(undefined),
    memory_summary: z.unknown().optional().catch(undefined),
  }).loose();
}
