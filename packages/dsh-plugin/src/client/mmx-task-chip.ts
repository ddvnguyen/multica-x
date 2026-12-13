import { requestRailEntry } from "./island";
import type { HostCreateElement } from "./seat";
import { selectShellPanel } from "./shell";
import {
  selectSessionIndicator,
  subscribe,
  type SessionIndicator,
} from "./steer-store";

/**
 * Compact MMX task indicator in dsh's session header (`conversation.session.header.actions`).
 *
 * Replaces the composer takeover (M-910): the shell keeps its native InputBar
 * untouched, and this chip simply shows that the session belongs to an MMX
 * task (`MMX · M-<n>` + running dot, or `MMX · M-<n> · ended` after the run
 * ends) and navigates back to the issue in the MMX island when clicked.
 *
 * Hook-free on purpose: `conversation.session.header.actions` is rendered by
 * dsh's React 18 tree, where this package's bundled React 19 hooks cannot run.
 */

export const MMX_TASK_CHIP_ENTRY = {
  name: "conversation.session.header.actions",
  id: "mmx-task-indicator",
  order: 30,
  label: "MMX task",
} as const;

const CHIP_STYLE = {
  display: "inline-flex",
  alignItems: "center",
  gap: "6px",
  padding: "2px 6px",
  border: "0",
  borderRadius: "4px",
  background: "transparent",
  color: "var(--dsw-alias-text-secondary, currentColor)",
  font: "inherit",
  fontSize: "12px",
  lineHeight: "1",
  whiteSpace: "nowrap",
  cursor: "pointer",
} as const;

const ENDED_CHIP_STYLE = {
  ...CHIP_STYLE,
  color: "var(--dsw-alias-text-tertiary, currentColor)",
} as const;

const DOT_STYLE = {
  width: "6px",
  height: "6px",
  borderRadius: "9999px",
  background: "var(--dsw-alias-status-success, #22c55e)",
  flexShrink: "0",
} as const;

/** Format the issue label shown in the chip (`M-846` or short issue id). */
export function formatIndicatorLabel(indicator: SessionIndicator): string {
  const issueLabel = indicator.owner.issueIdentifier ?? indicator.owner.issueId.slice(0, 8);
  return indicator.status === "ended"
    ? `MMX · ${issueLabel} · ended`
    : `MMX · ${issueLabel}`;
}

/** Navigate to the owning MMX issue in the island. */
export function openMmxIssue(issueId: string): void {
  requestRailEntry({ view: "issue", issueId });
  selectShellPanel("issues");
}

/**
 * Create the `conversation.session.header.actions` component for `apply`.
 */
export function createMmxTaskChip(createElement: HostCreateElement) {
  return function MmxTaskChip(props: { sessionId?: string }) {
    const sessionId = props.sessionId;
    let host: HTMLSpanElement | null = null;
    let unsubscribe: (() => void) | null = null;

    const paint = () => {
      if (host === null) return;
      const indicator = selectSessionIndicator(sessionId);
      if (indicator === null) {
        host.replaceChildren();
        return;
      }
      const doc = host.ownerDocument;
      const button = doc.createElement("button");
      button.type = "button";
      button.dataset.mmxTaskChip = "";
      button.dataset.mmxTaskStatus = indicator.status;
      button.dataset.mmxIssueId = indicator.owner.issueId;
      button.title = `Open ${indicator.owner.issueIdentifier ?? indicator.owner.issueId} in Multica`;
      Object.assign(
        button.style,
        indicator.status === "ended" ? ENDED_CHIP_STYLE : CHIP_STYLE,
      );
      if (indicator.status === "running") {
        const dot = doc.createElement("span");
        dot.dataset.mmxTaskDot = "";
        dot.setAttribute("aria-hidden", "true");
        Object.assign(dot.style, DOT_STYLE);
        button.appendChild(dot);
      }
      const label = doc.createElement("span");
      label.textContent = formatIndicatorLabel(indicator);
      button.appendChild(label);
      button.addEventListener("click", (event) => {
        event.preventDefault();
        event.stopPropagation();
        openMmxIssue(indicator.owner.issueId);
      });
      host.replaceChildren(button);
    };

    const ref = (node: HTMLElement | null) => {
      unsubscribe?.();
      unsubscribe = null;
      host = node as HTMLSpanElement | null;
      if (host === null) return;
      paint();
      unsubscribe = subscribe(paint);
    };

    return createElement("span", {
      ref,
      style: { display: "contents" },
    });
  };
}
