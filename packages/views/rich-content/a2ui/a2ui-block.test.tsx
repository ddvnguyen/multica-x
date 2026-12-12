/**
 * A2UI block rendering tests (M-883, Slice 2, jsdom).
 *
 * A closed fence with a valid trusted payload renders the native surface;
 * anything the envelope rejects renders the same CodeBlockShell source view
 * every other fence gets, with the reason inline. SSR `renderToString` never
 * suspends: the first frame is always the placeholder or the fallback.
 */
import { describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { renderToString } from "react-dom/server";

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

const VALID_BODY = JSON.stringify({
  version: "1.0",
  messages: [
    {
      version: "1.0",
      createSurface: { surfaceId: "s1" },
    },
    {
      version: "1.0",
      updateComponents: {
        surfaceId: "s1",
        components: [
          { id: "root", component: "Column", children: ["greeting"] },
          { id: "greeting", component: "Text", text: "hello a2ui" },
        ],
      },
    },
  ],
});

const EVIDENCE_BODY = JSON.stringify({
  version: "1.0",
  messages: [
    {
      version: "1.0",
      updateComponents: {
        surfaceId: "s2",
        components: [
          {
            id: "root",
            component: "AcEvidenceReport",
            title: "AC evidence",
            items: [
              {
                id: "AC1",
                status: "passed",
                command: "pnpm test",
                output: "12 passed",
              },
              { id: "AC2", status: "pending" },
            ],
          },
        ],
      },
    },
  ],
});

describe("A2uiBlock", () => {
  it("renders a valid trusted surface natively", async () => {
    const { container } = render(<A2uiBlock body={VALID_BODY} />);
    // The surface module is a dynamic import: its first compile in vitest can
    // exceed the 1s default wait, so give the lazy load room.
    await waitFor(
      () => {
        expect(screen.getByText("hello a2ui")).not.toBeNull();
      },
      { timeout: 5000 },
    );
    // Upgraded: not a plain code block.
    expect(container.querySelector("code.hljs")).toBeNull();
  });

  it("renders an ac-evidence-report surface", async () => {
    const { container } = render(<A2uiBlock body={EVIDENCE_BODY} />);
    await waitFor(
      () => {
        expect(screen.getByText("AC1")).not.toBeNull();
      },
      { timeout: 5000 },
    );
    expect(screen.getByText("passed")).not.toBeNull();
    expect(screen.getByText("pnpm test")).not.toBeNull();
    expect(container.querySelector("code.hljs")).toBeNull();
  });

  it("falls back to source with a diagnostic for an untrusted payload", async () => {
    const body = JSON.stringify({
      version: "1.0",
      messages: [
        {
          version: "1.0",
          updateComponents: {
            surfaceId: "s3",
            components: [{ id: "evil", component: "Button" }],
          },
        },
      ],
    });
    const { container } = render(<A2uiBlock body={body} />);
    await waitFor(() => {
      expect(screen.getByRole("note")).not.toBeNull();
    });
    expect(screen.getByRole("note").textContent).toContain("Button");
    // Source stays readable with copy chrome.
    expect(container.querySelector("code.hljs")).not.toBeNull();
  });

  it("falls back for an untrusted createSurface.catalogId inside messages", () => {
    const body = JSON.stringify({
      version: "1.0",
      messages: [
        {
          version: "1.0",
          createSurface: {
            surfaceId: "s4",
            catalogId: "https://evil.example/catalogs/a2ui.json",
          },
        },
      ],
    });
    const { container } = render(<A2uiBlock body={body} />);
    expect(screen.getByRole("note").textContent).toContain("untrusted catalog");
    expect(screen.getByRole("note").textContent).toContain("evil.example");
    expect(container.querySelector("code.hljs")).not.toBeNull();
  });

  it("falls back when the processor rejects a trusted-name payload", async () => {
    // Envelope-legal (trusted component name, string ids) but structurally
    // invalid: no `root` component. The surface host must report the processor
    // error so the block shows source + diagnostic instead of nothing.
    const body = JSON.stringify({
      version: "1.0",
      messages: [
        { version: "1.0", createSurface: { surfaceId: "s5" } },
        {
          version: "1.0",
          updateComponents: {
            surfaceId: "s5",
            components: [{ id: "orphan", component: "Text", text: "nope" }],
          },
        },
      ],
    });
    const { container } = render(<A2uiBlock body={body} />);
    await waitFor(
      () => {
        expect(screen.getByRole("note")).not.toBeNull();
      },
      { timeout: 5000 },
    );
    expect(screen.getByRole("note").textContent).toContain("strict validation");
    expect(container.querySelector("code.hljs")).not.toBeNull();
    expect(container.querySelector("[data-a2ui-loading]")).toBeNull();
  });

  it("falls back to source with a diagnostic for non-JSON", () => {
    const { container } = render(<A2uiBlock body="not json at all" />);
    expect(screen.getByRole("note").textContent).toContain("JSON");
    expect(container.querySelector("code.hljs")).not.toBeNull();
  });

  it("server-renders without suspending", () => {
    // Valid payload, first frame: the loading placeholder, never a throw.
    const validHtml = renderToString(<A2uiBlock body={VALID_BODY} />);
    expect(validHtml).toContain("data-a2ui-loading");
    // Invalid payload, first frame: the diagnostic fallback.
    const invalidHtml = renderToString(<A2uiBlock body="nope" />);
    expect(invalidHtml).toContain("role=\"note\"");
  });
});
