/**
 * Issue-surface A2UI action routing tests (M-884/M-885).
 *
 * Comment bodies never auto-submit: every action prefills that comment's reply
 * draft. Ask cards accept only a well-formed `answer-ask`.
 */
import { describe, expect, it } from "vitest";
import {
  askAnswersFromA2uiAction,
  issueCommentReplyDraftKey,
  prefillFromCommentA2uiAction,
} from "./a2ui-issue-actions";
import { formatA2uiUserAction, type A2uiUserAction } from "../../rich-content/a2ui/schema";

function action(overrides: Partial<A2uiUserAction> = {}): A2uiUserAction {
  return {
    name: "submit",
    surfaceId: "s1",
    sourceComponentId: "btn",
    timestamp: "2026-12-24T00:00:00.000Z",
    context: {},
    ...overrides,
  };
}

describe("comment A2UI action prefill", () => {
  it("uses the ReplyInput draft key for that issue + comment", () => {
    expect(issueCommentReplyDraftKey("issue-1", "comment-2")).toBe(
      "reply:issue-1:comment-2",
    );
  });

  it("prefills the formatted userAction when no userMessage is given", () => {
    const a = action({ context: { ticket: "M-885" } });
    expect(prefillFromCommentA2uiAction("issue-1", "comment-2", a)).toEqual({
      draftKey: "reply:issue-1:comment-2",
      text: formatA2uiUserAction(a),
    });
  });

  it("prefers an explicit userMessage", () => {
    const a = action({ name: "answer-ask", userMessage: "Yes, AC2 passed" });
    const prefill = prefillFromCommentA2uiAction("issue-1", "comment-2", a);
    expect(prefill.text).toBe("Yes, AC2 passed");
    expect(prefill.text).not.toContain("a2ui:userAction");
  });
});

describe("askAnswersFromA2uiAction", () => {
  it("returns null for any action other than answer-ask", () => {
    const answers = [{ selected: [0], text: "ok" }];
    expect(
      askAnswersFromA2uiAction(
        action({ name: "submit", context: { answers } }),
      ),
    ).toBeNull();
  });

  it("accepts a well-formed answer-ask payload", () => {
    const answers = [{ selected: [0, 2], text: "AC1 passed" }];
    expect(
      askAnswersFromA2uiAction(
        action({ name: "answer-ask", context: { answers } }),
      ),
    ).toEqual(answers);
  });

  it("rejects empty, partial or ill-shaped answers", () => {
    for (const bad of [
      undefined,
      [],
      "answers",
      [{ selected: "0", text: "x" }],
      [{ selected: [0, "1"], text: "x" }],
      [{ selected: [-1], text: "x" }],
      [{ selected: [0.5], text: "x" }],
      [{ selected: [Number.NaN], text: "x" }],
      [{ selected: [0] }],
      [{ text: "missing selected" }],
      [null],
    ]) {
      expect(
        askAnswersFromA2uiAction(
          action({ name: "answer-ask", context: { answers: bad } }),
        ),
      ).toBeNull();
    }
  });
});
