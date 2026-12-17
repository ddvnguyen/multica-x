// @vitest-environment node
import { afterEach, describe, expect, it, vi } from "vitest";
import { setApiInstance, type ApiClient } from "@multica/core/api";
import {
  chosenDefaultAnswer,
  EMPTY_OWNER_RETURN_DIGEST,
  ownerReturnDigestApi,
} from "./owner-return-digest-data";

const request = vi.fn();
setApiInstance({ request } as unknown as ApiClient);

afterEach(() => request.mockReset());

const CARD = {
  id: "card-1",
  issue_id: "issue-1",
  task_id: "task-1",
  agent_id: "agent-1",
  status: "answered",
  timeout_action: "auto_approve",
  answered_by_type: "auto_default",
  answered_at: "2026-12-17T09:00:00Z",
  questions: [
    {
      prompt: "Which lane?",
      multiple: false,
      options: [{ label: "Web" }, { label: "Mobile" }],
    },
  ],
  answers: [{ selected: [1], text: "" }],
};

const PLAN = {
  id: "plan-1",
  issue_id: "issue-2",
  task_id: "task-2",
  title: "Cutover",
  status: "in_review",
  revision: 3,
  sections: [{ sectionId: "s1", heading: "Scope", markdown: "Two lanes." }],
};

describe("ownerReturnDigestApi", () => {
  it("reads the workspace-scoped digest and keeps all three lists", async () => {
    request.mockResolvedValue({
      wait_cards: [{ ...CARD, id: "wait-1", status: "open", answers: undefined }],
      open_plans: [PLAN],
      auto_default_cards: [CARD],
    });

    const digest = await ownerReturnDigestApi.get("ws-1");

    expect(request).toHaveBeenCalledExactlyOnceWith(
      "/api/workspaces/ws-1/owner-return-digest",
      expect.objectContaining({ signal: undefined }),
    );
    expect(digest.wait_cards[0]?.status).toBe("open");
    expect(digest.open_plans[0]?.title).toBe("Cutover");
    expect(digest.auto_default_cards[0]?.answered_by_type).toBe("auto_default");
    expect(digest.auto_default_cards[0]?.questions[0]?.options[1]?.label).toBe("Mobile");
  });

  it("decodes stored JSON columns that arrive as base64 strings", async () => {
    const encode = (value: unknown) => Buffer.from(JSON.stringify(value)).toString("base64");
    request.mockResolvedValue({
      wait_cards: [{ ...CARD, questions: encode(CARD.questions) }],
      open_plans: [{ ...PLAN, sections: encode(PLAN.sections), submitted_revision: null }],
      auto_default_cards: [
        {
          ...CARD,
          // Older cards omit `multiple` and `text` on the stored answer.
          questions: encode([{ prompt: "Which lane?", options: [{ label: "Mobile" }] }]),
          answers: encode([{ selected: [0] }]),
        },
      ],
    });

    const digest = await ownerReturnDigestApi.get("ws-1");

    expect(digest.wait_cards[0]?.questions[0]?.prompt).toBe("Which lane?");
    expect(digest.auto_default_cards[0]?.answers?.[0]?.selected).toEqual([0]);
    expect(digest.open_plans[0]?.sections[0]?.heading).toBe("Scope");
  });

  it("degrades to empty lists when an installed client meets a drifted body", async () => {
    request.mockResolvedValue({
      wait_cards: "not-a-list",
      open_plans: null,
      auto_default_cards: [{ ...CARD, questions: null }],
    });

    const digest = await ownerReturnDigestApi.get("ws-1");

    expect(digest.wait_cards).toEqual([]);
    expect(digest.open_plans).toEqual([]);
    expect(digest.auto_default_cards).toEqual([]);
  });

  it("falls back to the empty digest when the body is not an object", async () => {
    request.mockResolvedValue("garbage");
    await expect(ownerReturnDigestApi.get("ws-1")).resolves.toEqual(EMPTY_OWNER_RETURN_DIGEST);
  });

  it("posts confirm and reopen to the card's owner-only routes", async () => {
    request.mockResolvedValue({ card: CARD });

    await ownerReturnDigestApi.act("ws-1", "card-1", "confirm-auto-default");
    await ownerReturnDigestApi.act("ws-1", "card-1", "reopen");

    expect(request).toHaveBeenNthCalledWith(
      1,
      "/api/workspaces/ws-1/question-cards/card-1/confirm-auto-default",
      { method: "POST" },
    );
    expect(request).toHaveBeenNthCalledWith(
      2,
      "/api/workspaces/ws-1/question-cards/card-1/reopen",
      { method: "POST" },
    );
  });
});

describe("chosenDefaultAnswer", () => {
  const question = {
    prompt: "Which lane?",
    multiple: false,
    options: [{ label: "Web" }, { label: "Mobile" }],
  };

  it("names the option a timeout selected", () => {
    expect(chosenDefaultAnswer(question, { selected: [1], text: "" })).toBe("Mobile");
  });

  it("keeps free text alongside or instead of a selected option", () => {
    expect(chosenDefaultAnswer(question, { selected: [0], text: "after review" })).toBe(
      "Web — after review",
    );
    expect(chosenDefaultAnswer(question, { selected: [], text: "something else" })).toBe(
      "something else",
    );
  });

  it("has nothing to show for a missing answer", () => {
    expect(chosenDefaultAnswer(question, undefined)).toBe("");
  });
});
