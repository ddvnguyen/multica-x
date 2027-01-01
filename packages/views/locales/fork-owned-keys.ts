/**
 * English keys this fork added on top of upstream v0.8.2, collapsed to the
 * shortest subtree whose every EN key is fork-owned.
 *
 * The locale parity test guards that no upstream string silently falls back to
 * English in a translated bundle. Fork-owned strings have no upstream
 * counterpart, so that guard skips them: translating the fork's own surfaces
 * (agent questions, plan review, decisions, steering, saved views, …) is a
 * product-localization task, not something an upstream sync performs. Russian is
 * the locale that still renders English for them.
 *
 * Derived from the v0.8.2 sync by comparing plural-normalized EN key sets;
 * an empty list means upstream has no such namespace at all. When a sync brings
 * upstream keys into one of these subtrees, split the prefix so the new upstream
 * keys fall back under test coverage. Extend the table when fork work adds a
 * surface.
 */
export const FORK_OWNED_PREFIXES: Readonly<Record<string, readonly string[]>> = {
  decisions: [],
  inbox: [
  ],
  issues: [
    "table.export_success",
    "activity.wakeup_enabled",
    "wakeups.create.events_selected",
    "wakeups.upcoming",
  ],
  moct: [],
};

/**
 * Whether an EN key (plural suffixes normalized, dot-separated path) belongs to
 * a surface the fork owns rather than to upstream.
 */
export function isForkOwnedKey(namespace: string, key: string): boolean {
  const prefixes = FORK_OWNED_PREFIXES[namespace];
  if (prefixes === undefined) return false;
  if (prefixes.length === 0) return true;
  return prefixes.some(
    (prefix) =>
      key === prefix ||
      key.startsWith(prefix + ".") ||
      key === `${prefix}_count`,
  );
}

/** Whether every EN key in a namespace is fork-owned. */
export function isForkOwnedNamespace(
  namespace: string,
  keys: readonly string[],
): boolean {
  return keys.length > 0 && keys.every((key) => isForkOwnedKey(namespace, key));
}
