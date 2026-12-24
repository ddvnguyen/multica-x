/**
 * Issue-surface routing for A2UI `userAction`s (M-884/M-885).
 *
 * Two explicit hosts, no implicit side effects:
 *  - Comment bodies NEVER auto-submit a comment. Every action (including
 *    `answer-ask`, which belongs to an open ask card) prefills the reply draft
 *    for that comment, using the same draft key `ReplyInput` already owns.
 *  - Ask cards accept ONLY `answer-ask` from a surface rendered inside an open
 *    question card, and route it through the existing answer mutation. Other
 *    actions are inert there.
 */

import type { AgentAnswerDraft } from "@multica/core/issues/agent-question";
import { useCommentDraftStore, type CommentDraftKey } from "@multica/core/issues/stores";
import {
  formatA2uiUserAction,
  type A2uiUserAction,
} from "../../rich-content/a2ui/schema";

/** Reply draft key a comment's A2UI action prefills (`ReplyInput` key shape). */
export function issueCommentReplyDraftKey(
  issueId: string,
  commentId: string,
): CommentDraftKey {
  return `reply:${issueId}:${commentId}`;
}

export interface CommentA2uiActionPrefill {
  readonly draftKey: CommentDraftKey;
  readonly text: string;
}

/**
 * Map one comment-body action to a reply draft prefill. Never a submit.
 */
export function prefillFromCommentA2uiAction(
  issueId: string,
  commentId: string,
  action: A2uiUserAction,
): CommentA2uiActionPrefill {
  return {
    draftKey: issueCommentReplyDraftKey(issueId, commentId),
    text:
      action.userMessage !== undefined && action.userMessage.length > 0
        ? action.userMessage
        : formatA2uiUserAction(action),
  };
}

/**
 * Route one comment-thread A2UI action to its thread ROOT's reply draft.
 * Replies can target another reply, so callers always pass the thread root id
 * (the only ReplyInput key a composer listens to is `reply:${issueId}:${rootId}`).
 */
export function prefillCommentA2uiDraft(
  issueId: string,
  threadRootId: string,
  action: A2uiUserAction,
): void {
  const prefill = prefillFromCommentA2uiAction(issueId, threadRootId, action);
  useCommentDraftStore.getState().setDraft(prefill.draftKey, prefill.text);
}

/**
 * Answers carried by an `answer-ask` action bound to an open question card,
 * or null when the action is not a well-formed answer. Shape matches
 * `AgentAnswerDraft` so the ask mutation can consume it directly.
 */
export function askAnswersFromA2uiAction(
  action: A2uiUserAction,
): AgentAnswerDraft[] | null {
  if (action.name !== "answer-ask") return null;
  const answers = action.context.answers;
  if (!Array.isArray(answers) || answers.length === 0) return null;
  const valid = answers.every((entry) => {
    if (typeof entry !== "object" || entry === null) return false;
    const draft = entry as { selected?: unknown; text?: unknown };
    return (
      Array.isArray(draft.selected) &&
      draft.selected.every(
        (index) => typeof index === "number" && Number.isInteger(index) && index >= 0,
      ) &&
      typeof draft.text === "string"
    );
  });
  return valid ? (answers as AgentAnswerDraft[]) : null;
}
