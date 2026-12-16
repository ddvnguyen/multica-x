import type { OwnerPresenceSnapshot, OwnerPresenceState } from "../fork";

/**
 * Owner presence for the DSH rail, outside React.
 *
 * `sidebar.toggle.badge` is rendered by dsh's React 18 tree while the island's
 * hooks belong to bundled React 19, so the badge cannot read a hook. The
 * island's reporter pushes the snapshot into this store, which paints every
 * attached badge. No React import lives here, by design.
 */

const UNKNOWN: OwnerPresenceSnapshot = {
  state: "unknown",
  since: null,
  lastBeatAt: null,
  surfaces: [],
};

let snapshot: OwnerPresenceSnapshot = UNKNOWN;
const listeners = new Set<() => void>();
const badges = new Set<HTMLElement>();

export function getOwnerPresence(): OwnerPresenceSnapshot {
  return snapshot;
}

export function subscribeOwnerPresence(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/**
 * Publish a snapshot. Missing data keeps the neutral state: a failed read must
 * never look online, and must never claim the Owner went offline.
 */
export function setOwnerPresence(next: OwnerPresenceSnapshot | null | undefined): void {
  const state: OwnerPresenceState = next?.state ?? "unknown";
  const since = next?.since ?? null;
  if (snapshot.state === state && snapshot.since === since) return;
  snapshot = {
    state,
    since,
    lastBeatAt: next?.lastBeatAt ?? null,
    surfaces: next?.surfaces ?? [],
  };
  for (const listener of [...listeners]) listener();
  for (const badge of badges) paintBadge(badge);
}

const LABELS: Record<OwnerPresenceState, string> = {
  online: "Owner online",
  offline: "Owner offline",
  unknown: "Owner status unknown",
};

const COLORS: Record<OwnerPresenceState, string> = {
  online: "var(--dsw-alias-status-success, #22c55e)",
  offline: "var(--dsw-alias-text-tertiary, #6b7280)",
  unknown: "var(--dsw-alias-text-tertiary, #6b7280)",
};

/** Paint one badge imperatively; the shell's React only sets the ref. */
export function paintOwnerPresenceBadge(node: HTMLElement, value = snapshot): void {
  const state: OwnerPresenceState = value.state;
  node.dataset.ownerPresence = state;
  node.setAttribute("aria-label", LABELS[state]);
  node.title = value.since ? `${LABELS[state]} · ${value.since}` : LABELS[state];
  node.style.background = COLORS[state];
  node.style.opacity = state === "unknown" ? "0.45" : "1";
}

function paintBadge(node: HTMLElement): void {
  paintOwnerPresenceBadge(node, snapshot);
}

/** Keep `node` painted until it detaches; the ref hook-free component uses this. */
export function attachOwnerPresenceBadge(node: HTMLElement): () => void {
  badges.add(node);
  paintBadge(node);
  return () => {
    badges.delete(node);
  };
}
