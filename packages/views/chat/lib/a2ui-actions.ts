/**
 * Chat routing for A2UI `userAction`s (M-884/M-885).
 *
 * Both chat entry points (`chat-window.tsx` FAB and `chat-page.tsx`) share one
 * rule: an A2UI action becomes a normal follow-up turn carrying the canonical
 * `a2ui:userAction <json>` prompt text (same contract as DSH
 * `formatA2uiUserAction`), and the same disabled gate as quick actions applies
 * — nothing is sent while a turn is pending, the session is archived or the
 * agent is not runnable.
 */

import {
  formatA2uiUserAction,
  type A2uiUserAction,
} from "../../rich-content/a2ui/schema";

export function dispatchChatA2uiAction(
  action: A2uiUserAction,
  options: {
    disabled: boolean;
    send: (prompt: string) => unknown;
  },
): boolean {
  if (options.disabled) return false;
  const prompt = formatA2uiUserAction(action);
  try {
    void Promise.resolve(options.send(prompt)).catch(() => undefined);
  } catch {
    // A send failure is surfaced by the chat controller (toast), never here.
  }
  return true;
}
