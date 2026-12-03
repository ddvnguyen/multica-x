import {
  DEFAULT_SESSION_POLICY,
  type SessionPolicy,
} from "@multica/core/types";

/**
 * The session-management settings contract the server merges at claim time
 * (M-684 S2): Agent > Runtime > built-ins. The UI only ever shows the level it
 * is editing and, next to each empty field, the value that level inherits —
 * editing one field must not silently pin unrelated ones.
 */
export type SessionPolicyField = keyof SessionPolicy;

export const SESSION_POLICY_FIELDS: SessionPolicyField[] = [
  "policy",
  "scope",
  "resume_max_idle_minutes",
  "cache_write_policy",
  "fork_when_warm",
  "fork_max_idle_minutes",
  "context_ceiling_tokens",
  "auto_compact_tokens",
];

export const SESSION_POLICY_MODES = [
  "always_new",
  "resume_within_window",
  "fork_on_new_thread",
  "always_resume",
] as const;

export const SESSION_BINDINGS = ["issue", "thread"] as const;

export const CACHE_WRITE_POLICIES = [
  "provider_default",
  "5m",
  "1h",
  "off",
] as const;

export const SESSION_POLICY_IDLE_MAX = 30 * 24 * 60;
export const SESSION_POLICY_TOKENS_MAX = 10_000_000;

export type ResolvedSessionPolicy = {
  policy: NonNullable<SessionPolicy["policy"]>;
  scope: NonNullable<SessionPolicy["scope"]>;
  resume_max_idle_minutes: NonNullable<SessionPolicy["resume_max_idle_minutes"]>;
  cache_write_policy: NonNullable<SessionPolicy["cache_write_policy"]>;
  fork_when_warm: boolean;
  fork_max_idle_minutes: number;
  context_ceiling_tokens: NonNullable<SessionPolicy["context_ceiling_tokens"]>;
  auto_compact_tokens: NonNullable<SessionPolicy["auto_compact_tokens"]>;
};

/**
 * resolveSessionPolicy mirrors the server's merge: the level being edited over
 * what it inherits, then two properties of the merged result — auto-compact is
 * clamped to the context ceiling, and fork_when_warm defaults to true only for
 * fork_on_new_thread.
 */
export function resolveSessionPolicy(
  level: SessionPolicy | null | undefined,
  inherited: SessionPolicy | null | undefined = DEFAULT_SESSION_POLICY,
): ResolvedSessionPolicy {
  const policy = (level?.policy ?? inherited?.policy ?? DEFAULT_SESSION_POLICY.policy) as NonNullable<SessionPolicy["policy"]>;
  const ceiling = (level?.context_ceiling_tokens ??
    inherited?.context_ceiling_tokens ??
    DEFAULT_SESSION_POLICY.context_ceiling_tokens) as number;
  const autoCompact = Math.min(
    (level?.auto_compact_tokens ??
      inherited?.auto_compact_tokens ??
      DEFAULT_SESSION_POLICY.auto_compact_tokens) as number,
    ceiling,
  );
  const cacheWritePolicy = (level?.cache_write_policy ??
    inherited?.cache_write_policy ??
    DEFAULT_SESSION_POLICY.cache_write_policy) as NonNullable<SessionPolicy["cache_write_policy"]>;
  const forkWhenWarm = (level?.fork_when_warm ??
    inherited?.fork_when_warm ??
    policy === "fork_on_new_thread") as boolean;
  const forkMaxIdle =
    level?.fork_max_idle_minutes ??
    inherited?.fork_max_idle_minutes ??
    null;
  const resolvedForkMaxIdle =
    forkMaxIdle !== null && forkMaxIdle !== undefined
      ? forkMaxIdle
      : cacheWritePolicy === "1h"
        ? 60
        : 5;

  return {
    policy,
    scope: (level?.scope ?? inherited?.scope ?? DEFAULT_SESSION_POLICY.scope) as NonNullable<SessionPolicy["scope"]>,
    resume_max_idle_minutes:
      (level?.resume_max_idle_minutes ??
      inherited?.resume_max_idle_minutes ??
      DEFAULT_SESSION_POLICY.resume_max_idle_minutes) as number,
    cache_write_policy: cacheWritePolicy,
    fork_when_warm: forkWhenWarm,
    fork_max_idle_minutes: resolvedForkMaxIdle,
    context_ceiling_tokens: ceiling,
    auto_compact_tokens: autoCompact,
  };
}

/** True when this level sets the field itself (as opposed to inheriting it). */
export function isOverridden(
  level: SessionPolicy | null | undefined,
  field: SessionPolicyField,
): boolean {
  return level?.[field] !== undefined && level?.[field] !== null;
}

/**
 * setPolicyField returns a copy of the level with one field replaced. A null
 * value removes the field, which is reset-to-inherited for that field alone.
 */
export function setPolicyField<K extends SessionPolicyField>(
  level: SessionPolicy | null | undefined,
  field: K,
  value: SessionPolicy[K] | null,
): SessionPolicy {
  const next: SessionPolicy = { ...(level ?? {}) };
  if (value === null || value === undefined) {
    delete next[field];
    return next;
  }
  next[field] = value;
  return next;
}

/** Drop fields the level does not set, so the wire object stays minimal. */
export function sessionPolicyForWrite(policy: SessionPolicy): SessionPolicy {
  return Object.fromEntries(
    Object.entries(policy).filter(([, value]) => value !== undefined && value !== null),
  ) as SessionPolicy;
}

export type SessionCapability =
  | "resume"
  | "cache_write"
  | "auto_compact"
  | "fork";

/**
 * What each harness actually wires today, so the badges do not promise knobs
 * the backends ignore. Cache-write TTL and auto-compact are Claude only;
 * Codex wires auto-compact through `model_auto_compact_token_limit`. Resume is
 * the S1 gate and applies to every harness. Fork is carried in the policy but
 * no backend supports it yet (S3 / M-669).
 */
export function sessionCapabilities(
  provider: string | null | undefined,
): Record<SessionCapability, boolean> {
  const normalized = (provider ?? "").toLowerCase();
  switch (normalized) {
    case "claude":
      return { resume: true, cache_write: true, auto_compact: true, fork: false };
    case "codex":
      return { resume: true, cache_write: false, auto_compact: true, fork: false };
    default:
      return { resume: true, cache_write: false, auto_compact: false, fork: false };
  }
}
