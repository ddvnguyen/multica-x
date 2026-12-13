import type { HostCreateElement } from "./seat";
import { selectOwnedSession, subscribe, type OwnedSession } from "./steer-store";
import { requestRailEntry } from "./island";

/**
 * Compact MMX task indicator chip for the session header actions slot.
 *
 * Shown when exactly one running MMX task owns the session.
 *
 * Hidden when the session has no owner or when two tasks claim it (ambiguous).
 * Hidden when `issueId` is empty (no issue to navigate to).
 *
 * Click navigates to the issue detail page via requestRailEntry.
 *
 * Hook-free: shell React 18 renders this component, so no hooks are used.
 * Element creation is delegated to the shell's createElement.
 */

const CHIP_STYLE: Record<string, string> = {
  display: "inline-flex",
  alignItems: "center",
  gap: "5px",
  padding: "2px 8px 2px 7px",
  borderRadius: "9999px",
  fontSize: "11px",
  fontWeight: "500",
  lineHeight: "1",
  cursor: "pointer",
  border: "1px solid var(--border)",
  background: "var(--background)",
  color: "var(--foreground)",
  whiteSpace: "nowrap",
  userSelect: "none",
};

const DOT_RUNNING_STYLE: Record<string, string> = {
  display: "inline-block",
  width: "6px",
  height: "6px",
  borderRadius: "50%",
  background: "var(--multica-accent, #22c55e)",
  flexShrink: "0",
};



/**
 * Factory: returns a hook-free component that the shell renders inside
 * `conversation.session.header.actions`. The component receives `{ sessionId }`
 * from the slot and renders `null` when the session is not owned by exactly one
 * MMX task.
 */
export function createTaskIndicatorChip(
  createElement: HostCreateElement,
): (props: { sessionId?: string }) => unknown {
  /**
   * The chip subscribes to steer-store at the factory level (once per
   * registration) and reads the current owned-session state via a closure
   * variable. The ref callback fires on mount/unmount; it calls `render()`
   * to force React to re-render by triggering a state update through the
   * component's own ref identity pattern.
   *
   * Since we cannot use hooks, we use a closure variable that stores the
   * latest owned-session state, and a ref callback that subscribes on mount.
   * The component reads the closure variable on each render. To trigger a
   * re-render when the store changes, we rely on the slot host re-rendering
   * (the shell re-renders header actions when the session changes) combined
   * with the subscription keeping the closure variable fresh for the next
   * render cycle.
   */
  let latestOwned: OwnedSession | null = null;
  let unsub: (() => void) | null = null;

  const refreshOwned = (sessionId: string | undefined): void => {
    latestOwned = selectOwnedSession(sessionId);
  };

  return function MulticaTaskIndicatorChip({ sessionId }: { sessionId?: string }) {
    // Ensure subscription is active.
    if (unsub === null) {
      unsub = subscribe(() => {
        refreshOwned(sessionId);
      });
    }

    // Read current state for this render.
    refreshOwned(sessionId);
    const owned = latestOwned;

    // Hide when no owner, ambiguous (already null from selectOwnedSession),
    // or no issue to navigate to.
    if (owned === null || owned.issueId === "") {
      return null;
    }

    const label = owned.issueIdentifier != null
      ? `MMX · ${owned.issueIdentifier}`
      : `MMX · ${owned.issueId}`;

    const handleClick = (): void => {
      requestRailEntry({ view: "issue", issueId: owned.issueId });
    };

    return createElement(
      "button",
      {
        type: "button",
        "data-multica-task-indicator": "",
        title: `Open issue ${label}`,
        style: CHIP_STYLE,
        onClick: handleClick,
      },
      createElement("span", { style: DOT_RUNNING_STYLE, "aria-hidden": "true" }),
      label,
    );
  };
}

/**
 * Unsubscribe helper: call this when the component is unmounted (e.g. from
 * a cleanup path in the apply function). Currently unused because the
 * subscription is scoped to the factory closure and the shell unmounts
 * the component when the page unloads, at which point the closure is
 * garbage-collected along with the subscriber.
 */
export function resetTaskIndicator(): void {
  // Intentionally empty: no module-level subscription to clean up.
}