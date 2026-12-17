import type { HostCreateElement } from "./seat";
import {
  attachOwnerPresenceBadge,
  getOwnerPresence,
  paintOwnerPresenceBadge,
  subscribeOwnerPresence,
} from "./owner-presence-store";

/**
 * Compact Owner-presence dot in the dsh rail's badge seat
 * (`sidebar.toggle.badge`).
 *
 * Hook-free on purpose: the shell owns that slot with React 18, where this
 * package's bundled React 19 hooks cannot run. The island reporter writes the
 * store; this component only paints and repaints one span.
 */
export const OWNER_PRESENCE_BADGE_ENTRY = {
  name: "sidebar.toggle.badge",
  id: "owner-presence-indicator",
  order: 10,
  label: "Owner presence",
} as const;

const DOT_STYLE = {
  display: "block",
  width: "7px",
  height: "7px",
  borderRadius: "9999px",
  flexShrink: "0",
  boxShadow: "0 0 0 2px var(--dsw-alias-surface-base, transparent)",
} as const;

export function createOwnerPresenceBadge(createElement: HostCreateElement) {
  return function OwnerPresenceBadge() {
    let host: HTMLElement | null = null;
    let detach: (() => void) | null = null;
    let unsubscribe: (() => void) | null = null;

    const ref = (node: HTMLElement | null): void => {
      detach?.();
      detach = null;
      unsubscribe?.();
      unsubscribe = null;
      host = node;
      if (host === null) return;
      detach = attachOwnerPresenceBadge(host);
      unsubscribe = subscribeOwnerPresence(() => {
        if (host !== null) paintOwnerPresenceBadge(host);
      });
    };

    // Paint from the current value at mount; the store also paints on attach,
    // so this only covers a snapshot that arrived between render and ref.
    const initial = getOwnerPresence();
    return createElement("span", {
      ref,
      "data-multica-owner-presence": initial.state,
      role: "img",
      "aria-label": "Owner status unknown",
      title: "Owner status unknown",
      style: DOT_STYLE,
    });
  };
}
