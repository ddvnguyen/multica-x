import { providerDisplayName } from "@multica/core/runtimes";
import type { ModelTier, ModelTierMember } from "@multica/core/types";

/**
 * M-493: the flat "#tier · model" list no longer describes the data. A tier is
 * now a profile (M-481) with ordered (harness, model, runtime) members, and the
 * same model can be served by several harnesses. This module turns the tier
 * list plus its member lists into the model → harness → runtime tree the
 * pickers navigate. It is deliberately pure so the ordering and fallback rules
 * are testable without a DOM or a Query client.
 *
 * "Harness" is the UI name for `provider` (there is no harness table); the
 * runtime is the optional `runtime_id` on a member. A tier with no members —
 * an older backend, or a row created before M-481 — still appears through its
 * legacy provider/model/runtime columns so nobody loses a selectable tier.
 */

/** One leaf of the tree: a concrete (tier, optional member) pair. */
export interface TierPickEntry {
  /** Stable React key: tier id plus member id (or "legacy"). */
  key: string;
  tier: ModelTier;
  member?: ModelTierMember;
  model: string;
  provider: string;
  runtimeId?: string;
  /** Human labels for each step. */
  modelLabel: string;
  providerLabel: string;
  runtimeLabel: string;
  tierLabel: string;
  /** Sort weight: tier idx first, then the member's pick position. */
  order: number;
}

export interface TierPickHarness {
  /** Lowercased provider slug. */
  key: string;
  label: string;
  entries: TierPickEntry[];
}

export interface TierPickModel {
  /** Lowercased model id, used for grouping and step transitions. */
  key: string;
  label: string;
  harnesses: TierPickHarness[];
}

export interface BuildTierPickTreeOptions {
  /** Include disabled tiers/members (admin editors need them; pickers do not). */
  includeDisabled?: boolean;
  /** Resolves a runtime id to its display name from the runtime list. */
  runtimeLabel?: (runtimeId: string) => string | undefined;
}


/**
 * M-756 gap 4: shared availability check for tier pickers. A tier is hidden
 * (not just greyed) when it is disabled, cooling down at the tier level, or
 * when every one of its enabled members is cooling down. Owner-only tiers are
 * NOT hidden here — they stay greyed (disabled with an "owner only" reason).
 */
export function isFutureCooldown(until: string | undefined | null, now: number = Date.now()): boolean {
  if (!until) return false;
  const t = new Date(until).getTime();
  return Number.isFinite(t) && t > now;
}

export function tierAllMembersCooling(
  members: readonly { enabled?: boolean; cooldown_until?: string }[] | undefined,
  now: number = Date.now(),
): boolean {
  const enabled = (members ?? []).filter((m) => m.enabled !== false);
  if (enabled.length === 0) return false;
  return enabled.every((m) => isFutureCooldown(m.cooldown_until, now));
}

export function isTierAvailableForPick(
  tier: { enabled?: boolean; cooldown_until?: string },
  members: readonly { enabled?: boolean; cooldown_until?: string }[] | undefined,
  now: number = Date.now(),
): boolean {
  if (tier.enabled === false) return false;
  if (isFutureCooldown(tier.cooldown_until, now)) return false;
  if (tierAllMembersCooling(members, now)) return false;
  return true;
}

const byOrder = (a: TierPickEntry, b: TierPickEntry): number =>
  a.order - b.order || (a.tier?.name ?? "").localeCompare(b.tier?.name ?? "") || (a.key ?? "").localeCompare(b.key ?? "");

/**
 * Group the eligible tiers into model → harness → runtime entries.
 *
 * Callers pass an already agent-filtered tier list; this function only applies
 * the enabled/disabled rule and the member fallbacks, so the same tree can be
 * reused by single-select and multi-select pickers.
 */
export function buildTierPickTree(
  tiers: readonly ModelTier[],
  membersByTier: ReadonlyMap<string, readonly ModelTierMember[]> = new Map(),
  options: BuildTierPickTreeOptions = {},
): TierPickModel[] {
  const entries: TierPickEntry[] = [];

  for (const tier of tiers) {
    if (!options.includeDisabled && tier.enabled === false) continue;

    const rawMembers = membersByTier.get(tier.id) ?? [];
    // M-756 gap 4: hide cooling tiers and tiers whose enabled members are
    // all cooling (unless includeDisabled, e.g. admin editors).
    if (!options.includeDisabled) {
      if (isFutureCooldown(tier.cooldown_until)) continue;
      if (tierAllMembersCooling(rawMembers)) continue;
    }

    const members = rawMembers.filter(
      (member) => options.includeDisabled || member.enabled !== false,
    );
    const orderedMembers = [...members].sort(
      (a, b) => a.position - b.position || (a.created_at ?? "").localeCompare(b.created_at ?? "") || (a.id ?? "").localeCompare(b.id ?? ""),
    );
    const effectiveMembers: Array<ModelTierMember | undefined> = orderedMembers.length
      ? orderedMembers
      : [undefined];

    for (const member of effectiveMembers) {
      const model = (member?.model || tier.model || "").trim();
      const provider = (member?.provider || tier.provider || "").trim();
      if (!model && !provider) continue;

      const runtimeId = member?.runtime_id || tier.runtime_id || undefined;
      const runtimeLabel = runtimeId
        ? (options.runtimeLabel?.(runtimeId) || runtimeId.slice(0, 8))
        : provider
          ? providerDisplayName(provider)
          : "Runtime default";

      entries.push({
        key: `${tier.id}:${member?.id ?? "legacy"}`,
        tier,
        ...(member ? { member } : {}),
        model,
        provider,
        ...(runtimeId ? { runtimeId } : {}),
        modelLabel: model || "—",
        providerLabel: provider ? providerDisplayName(provider) : "—",
        runtimeLabel,
        tierLabel: `#${tier.name}`,
        order: tier.idx * 10_000 + (member?.position ?? 0),
      });
    }
  }

  entries.sort(byOrder);

  const models = new Map<string, TierPickModel>();
  for (const entry of entries) {
    const modelKey = entry.model.toLowerCase() || "—";
    let model = models.get(modelKey);
    if (!model) {
      model = { key: modelKey, label: entry.modelLabel, harnesses: [] };
      models.set(modelKey, model);
    }

    const providerKey = entry.provider.toLowerCase() || "—";
    let harness = model.harnesses.find((candidate) => candidate.key === providerKey);
    if (!harness) {
      harness = { key: providerKey, label: entry.providerLabel, entries: [] };
      model.harnesses.push(harness);
    }
    harness.entries.push(entry);
  }

  return [...models.values()].sort(
    (a, b) =>
      Math.min(...a.harnesses.flatMap((h) => h.entries.map((e) => e.order))) -
      Math.min(...b.harnesses.flatMap((h) => h.entries.map((e) => e.order))),
  );
}

/** The distinct models in a tree, useful for the first step's count badge. */
export function tierPickModelCount(model: TierPickModel): number {
  return model.harnesses.reduce((total, harness) => total + harness.entries.length, 0);
}

/** One flat Role tier row (M-957): the tier label plus the member a run will
 * actually land on. */
export interface TierPickRow {
  tier: ModelTier;
  /** Active member, or undefined when the tier only has legacy columns. */
  member?: ModelTierMember;
  provider: string;
  model: string;
  runtimeId?: string;
  /** Enabled, non-cooling members — how many runtimes a run could land on. */
  activeMemberCount: number;
}

/**
 * The member a run will actually use (M-957): first enabled, non-cooling
 * member in position order, falling back to the first enabled member (and
 * finally any member) so a tier that is entirely cooling still shows what it
 * would run.
 */
export function activeTierPickMember(
  members: readonly ModelTierMember[] | undefined,
  now: number = Date.now(),
): ModelTierMember | undefined {
  if (!members || members.length === 0) return undefined;
  const ordered = [...members].sort(
    (a, b) =>
      a.position - b.position ||
      (a.created_at ?? "").localeCompare(b.created_at ?? "") ||
      (a.id ?? "").localeCompare(b.id ?? ""),
  );
  const enabled = ordered.filter((member) => member.enabled !== false);
  return enabled.find((member) => !isFutureCooldown(member.cooldown_until, now)) ?? enabled[0] ?? ordered[0];
}

/**
 * Flat Role tier list for the picker (M-957): one row per eligible tier,
 * ordered by the role's tier `idx`, carrying the concrete member a run will
 * use. Replaces the model → runtime drill-down with a direct, scannable list.
 */
export function buildTierPickRows(
  tiers: readonly ModelTier[],
  membersByTier: ReadonlyMap<string, readonly ModelTierMember[]> = new Map(),
  options: { includeDisabled?: boolean; now?: number } = {},
): TierPickRow[] {
  const now = options.now;
  const rows: TierPickRow[] = [];

  for (const tier of tiers) {
    if (!options.includeDisabled && tier.enabled === false) continue;
    const rawMembers = membersByTier.get(tier.id) ?? [];
    if (!options.includeDisabled) {
      if (isFutureCooldown(tier.cooldown_until, now)) continue;
      if (tierAllMembersCooling(rawMembers, now)) continue;
    }
    const candidates = options.includeDisabled
      ? rawMembers
      : rawMembers.filter((member) => member.enabled !== false);
    const member = activeTierPickMember(candidates, now);
    const provider = (member?.provider || tier.provider || "").trim();
    const model = (member?.model || tier.model || "").trim();
    const runtimeId = member?.runtime_id || tier.runtime_id || undefined;
    if (!model && !provider) continue;
    rows.push({
      tier,
      ...(member ? { member } : {}),
      provider,
      model,
      ...(runtimeId ? { runtimeId } : {}),
      activeMemberCount: rawMembers.filter(
        (candidate) => candidate.enabled !== false && !isFutureCooldown(candidate.cooldown_until, now),
      ).length,
    });
  }

  return rows.sort(
    (a, b) => a.tier.idx - b.tier.idx || a.tier.name.localeCompare(b.tier.name),
  );
}
