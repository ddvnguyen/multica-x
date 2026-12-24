/**
 * Chat A2UI action routing tests (M-884/M-885).
 *
 * One rule for both chat entry points: an event action becomes a normal
 * follow-up turn carrying `a2ui:userAction <json>`, gated by the same disabled
 * flag as quick actions.
 */
import { describe, expect, it, vi } from "vitest";
import { dispatchChatA2uiAction } from "./a2ui-actions";

const ACTION = {
  name: "submit",
  surfaceId: "chat-surface",
  sourceComponentId: "approveBtn",
  timestamp: "2026-12-24T00:00:00.000Z",
  context: { ticket: "M-885" },
} as const;

describe("dispatchChatA2uiAction", () => {
  it("sends a follow-up turn with the canonical marker + JSON", () => {
    const send = vi.fn();
    const handled = dispatchChatA2uiAction(ACTION, {
      disabled: false,
      send,
    });
    expect(handled).toBe(true);
    expect(send).toHaveBeenCalledTimes(1);
    expect(send).toHaveBeenCalledWith(
      `a2ui:userAction ${JSON.stringify(ACTION)}`,
    );
  });

  it("does nothing while quick actions are disabled (pending/archived/non-runnable)", () => {
    const send = vi.fn();
    const handled = dispatchChatA2uiAction(ACTION, { disabled: true, send });
    expect(handled).toBe(false);
    expect(send).not.toHaveBeenCalled();
  });

  it("swallows a rejected send without throwing", async () => {
    const send = vi.fn().mockRejectedValue(new Error("network"));
    expect(() =>
      dispatchChatA2uiAction(ACTION, { disabled: false, send }),
    ).not.toThrow();
    await Promise.resolve();
    expect(send).toHaveBeenCalledTimes(1);
  });
});
