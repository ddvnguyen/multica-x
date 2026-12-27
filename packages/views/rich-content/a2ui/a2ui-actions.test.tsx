/**
 * A2UI userAction dispatch tests (M-884/M-885, jsdom).
 *
 * A surface rendered under `A2uiActionProvider` forwards a clicked Button /
 * submitted Form action as a structured `A2uiUserAction`; without a provider
 * the controls render but stay inert (read-only default).
 */
import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";

vi.mock("../../i18n", async () => {
  const editor = (await import("../../locales/en/editor.json")).default;
  return {
    useT: () => ({
      t: (select: (bundle: typeof editor) => string) => select(editor),
    }),
    useTimeAgo: () => "just now",
  };
});

import { A2uiBlock } from "./a2ui-block";
import { A2uiActionProvider } from "./action-context";

const BUTTON_BODY = JSON.stringify({
  version: "1.0",
  messages: [
    { version: "1.0", createSurface: { surfaceId: "act-surface" } },
    {
      version: "1.0",
      updateComponents: {
        surfaceId: "act-surface",
        components: [
          { id: "root", component: "Column", children: ["runBtn"] },
          {
            id: "runBtn",
            component: "Button",
            label: "Re-run checks",
            action: {
              event: { name: "submit", context: { ticket: "M-885" } },
            },
          },
        ],
      },
    },
  ],
});

const FORM_BODY = JSON.stringify({
  version: "1.0",
  messages: [
    { version: "1.0", createSurface: { surfaceId: "form-surface" } },
    {
      version: "1.0",
      updateComponents: {
        surfaceId: "form-surface",
        components: [
          { id: "root", component: "Form", child: "cols", submitLabel: "Send answer", action: { event: { name: "answer-ask", context: { q: "q1" } } } },
          {
            id: "cols",
            component: "Column",
            children: ["note"],
          },
          { id: "note", component: "TextField", label: "Note", value: "ok" },
        ],
      },
    },
  ],
});

describe("A2uiBlock userAction dispatch", () => {
  it("forwards a Button event action to the enclosing A2uiActionProvider", async () => {
    const onAction = vi.fn();
    render(
      <A2uiActionProvider onAction={onAction}>
        <A2uiBlock body={BUTTON_BODY} />
      </A2uiActionProvider>,
    );
    const button = await screen.findByRole(
      "button",
      { name: "Re-run checks" },
      { timeout: 5000 },
    );
    fireEvent.click(button);
    await waitFor(() => {
      expect(onAction).toHaveBeenCalledTimes(1);
    });
    const action = onAction.mock.calls[0]?.[0] as Record<string, unknown>;
    expect(action.name).toBe("submit");
    expect(action.surfaceId).toBe("act-surface");
    expect(action.sourceComponentId).toBe("runBtn");
    expect(action.context).toEqual({ ticket: "M-885" });
    expect(typeof action.timestamp).toBe("string");
    expect((action.timestamp as string).length).toBeGreaterThan(0);
  });

  it("forwards a Form submit event action", async () => {
    const onAction = vi.fn();
    render(
      <A2uiActionProvider onAction={onAction}>
        <A2uiBlock body={FORM_BODY} />
      </A2uiActionProvider>,
    );
    const submit = await screen.findByRole("button", { name: "Send answer" }, { timeout: 5000 });
    fireEvent.click(submit);
    await waitFor(() => {
      expect(onAction).toHaveBeenCalledTimes(1);
    });
    const action = onAction.mock.calls[0]?.[0] as Record<string, unknown>;
    expect(action.name).toBe("answer-ask");
    expect(action.surfaceId).toBe("form-surface");
    expect(action.sourceComponentId).toBe("root");
  });

  it("keeps controls inert without a provider", async () => {
    render(<A2uiBlock body={BUTTON_BODY} />);
    const button = await screen.findByRole(
      "button",
      { name: "Re-run checks" },
      { timeout: 5000 },
    );
    expect(() => fireEvent.click(button)).not.toThrow();
  });
});
