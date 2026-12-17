import { afterEach, describe, expect, it, vi } from "vitest";
import { render, fireEvent } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { EditorContent, useEditor, type Editor } from "@tiptap/react";
import { issueKeys } from "@multica/core/issues/queries";
import { workspaceKeys } from "@multica/core/workspace/queries";
import { searchIssues } from "@multica/core/search-index";
import type { Agent, Issue, ListIssuesCache } from "@multica/core/types";
import { createEditorExtensions } from "./index";

vi.mock("@multica/core/platform", () => ({
  getCurrentWsId: () => "ws-1",
}));

vi.mock("@multica/core/config", () => ({
  configStore: { getState: () => ({ featureFlags: { agent_role_type: true } }) },
  featureFlagEnabled: (flags: Record<string, boolean>, key: string) => flags?.[key] ?? false,
}));

vi.mock("@multica/core/feature-flags", () => ({
  AGENT_ROLE_TYPE_FLAG: "agent_role_type",
}));

vi.mock("@multica/core/auth", () => ({
  useAuthStore: { getState: () => ({ user: { id: "u-owner" } }) },
}));

vi.mock("../../issues/components/issue-mention-card", () => ({
  IssueMentionCard: ({ issueId }: { issueId: string }) => <span>{issueId}</span>,
}));

vi.mock("@multica/core/search-index", () => ({
  searchIssues: vi.fn().mockResolvedValue({ issues: [], total: 0 }),
  searchProjects: vi.fn().mockResolvedValue({ projects: [], total: 0 }),
}));

vi.mock("@multica/core/issue-statuses/hooks", () => ({
  useIssueStatuses: () => ({
    colorOf: () => "#6366f1",
    iconOf: () => "circle",
  }),
}));

vi.mock("../../i18n", async () => {
  const editor = (await import("../../locales/en/editor.json")).default;
  return {
    useT: () => ({
      t: (select: (bundle: typeof editor) => string) => select(editor),
    }),
  };
});

const AGENTS: Partial<Agent>[] = [
  { id: "agent-1", name: "Helper", subtype: "agent" },
  { id: "role-1", name: "Reviewer", subtype: "role", tier_role: "engineer" },
];

const MEMBERS = [{ user_id: "u-owner", name: "Henry", role: "owner" }];

function makeIssue(id: string, identifier: string, title: string): Issue {
  return {
    id,
    workspace_id: "ws-1",
    identifier,
    number: parseInt(identifier.split("-")[1] || "1", 10),
    title,
    description: null,
    status: "todo",
    status_category: "unstarted",
    priority: "medium",
    assignee_type: null,
    assignee_id: null,
    creator_type: "member",
    creator_id: "u-1",
    parent_issue_id: null,
    project_id: null,
    due_date: null,
    position: 0,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  } as Issue;
}

function makeQc(): QueryClient {
  const qc = new QueryClient();
  qc.getQueryData = ((key: unknown) => {
    const k = JSON.stringify(key);
    if (k === JSON.stringify(workspaceKeys.agents("ws-1"))) return AGENTS;
    if (k === JSON.stringify(workspaceKeys.members("ws-1"))) return MEMBERS;
    if (k === JSON.stringify([...workspaceKeys.tiers("ws-1"), "engineer"])) {
      return [{ id: "tier-r", name: "role-fast", enabled: true, model: "m", provider: "openai" }];
    }
    if (Array.isArray(key) && key[0] === "workspaces" && key[key.length - 1] === "members") return [];
    return undefined;
  }) as QueryClient["getQueryData"];
  qc.fetchQuery = vi.fn(async () => [
    { id: "tier-r", name: "role-fast", enabled: true, model: "m", provider: "openai" },
  ]) as QueryClient["fetchQuery"];
  qc.ensureQueryData = vi.fn(async () => []) as QueryClient["ensureQueryData"];
  return qc;
}

function typeIntoEditor(ed: Editor, text: string) {
  for (const ch of text) {
    const { from, to } = ed.state.selection;
    let handled = false;
    ed.view.someProp("handleTextInput", (fn) => {
      if (fn(ed.view, from, to, ch, () => ed.state.tr.insertText(ch, from, to))) {
        handled = true;
        return true;
      }
      return false;
    });
    if (!handled) {
      ed.view.dispatch(ed.state.tr.insertText(ch, from, to));
    }
  }
}

function TestHashEditor({
  qc,
  onReady,
}: {
  qc: QueryClient;
  onReady: (editor: Editor) => void;
}) {
  const editor = useEditor({
    extensions: createEditorExtensions({
      placeholder: "",
      queryClient: qc,
      enableSlashCommands: false,
      onUploadFileRef: { current: undefined },
    }),
    onCreate: ({ editor: created }) => onReady(created),
  });
  return (
    <QueryClientProvider client={qc}>
      <EditorContent editor={editor} />
    </QueryClientProvider>
  );
}

afterEach(() => {
  document.body.innerHTML = "";
});

describe("# issue quick mention", () => {
  async function mountEditor(
    seededIssues: Issue[] = [
      makeIssue("iss-1", "MUL-10790", "Fix button hover states"),
      makeIssue("iss-2", "MUL-10797", "Unified Notion writing UX"),
    ],
  ) {
    const qc = makeQc();
    const cache: ListIssuesCache = {
      byStatus: {
        unstarted: {
          issues: seededIssues,
          total: seededIssues.length,
        },
      },
    };
    qc.setQueryData(issueKeys.list("ws-1"), cache);

    let captured: Editor | null = null;
    render(
      <TestHashEditor
        qc={qc}
        onReady={(ed) => {
          captured = ed;
        }}
      />,
    );
    await vi.waitFor(() => {
      expect(captured).not.toBeNull();
    });
    return captured!;
  }

  it("opens issue picker on typed #, filters by identifier/title, and inserts issue mention", async () => {
    const ed = await mountEditor();
    typeIntoEditor(ed, "See #10797");

    await vi.waitFor(() => {
      const menu = document.querySelector('[data-kind="issue-hash-mention"]');
      expect(menu).not.toBeNull();
      expect(menu?.textContent).toContain("MUL-10797");
      expect(menu?.textContent).not.toContain("MUL-10790");
    });

    const option = document.querySelector(
      '[data-kind="issue-hash-mention"] [role="option"]',
    ) as HTMLButtonElement;
    fireEvent.click(option);

    expect(ed.getMarkdown().trim()).toBe("See [MUL-10797](mention://issue/iss-2)");
  });

  it("does not trigger on pasted #, mid-word #, or ## markdown headings", async () => {
    const ed = await mountEditor();

    // Pasted #10797 (not armed via handleTextInput)
    ed.commands.insertContent("Ref #10797");
    expect(document.querySelector('[data-kind="issue-hash-mention"]')).toBeNull();

    // Mid-word # (fails boundary check)
    ed.commands.setContent("foo");
    ed.commands.focus("end");
    typeIntoEditor(ed, "#");
    expect(document.querySelector('[data-kind="issue-hash-mention"]')).toBeNull();

    // Typing ## for heading 2 closes the picker immediately
    ed.commands.setContent("");
    ed.commands.focus("start");
    typeIntoEditor(ed, "#");
    await vi.waitFor(() => {
      expect(document.querySelector('[data-kind="issue-hash-mention"]')).not.toBeNull();
    });
    typeIntoEditor(ed, "#");
    await vi.waitFor(() => {
      expect(document.querySelector('[data-kind="issue-hash-mention"]')).toBeNull();
    });
  });

  it("does not trigger inside code blocks or inline code marks", async () => {
    const ed = await mountEditor();

    // Code block (e.g. Python/Bash comment `# todo`)
    ed.commands.setContent("```python\n\n```", { contentType: "markdown" });
    ed.commands.focus("start");
    typeIntoEditor(ed, "#todo");
    expect(document.querySelector('[data-kind="issue-hash-mention"]')).toBeNull();
    expect(ed.getMarkdown()).toContain("#todo");

    // Inline code mark
    ed.commands.setContent({
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: "flag ", marks: [{ type: "code" }] },
          ],
        },
      ],
    });
    ed.commands.focus("end");
    typeIntoEditor(ed, "#10797");
    expect(document.querySelector('[data-kind="issue-hash-mention"]')).toBeNull();
  });

  function seedMention(ed: Editor, attrs: Record<string, string>, trailingText = "") {
    ed.commands.setContent({
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "mention", attrs },
            ...(trailingText ? [{ type: "text", text: trailingText }] : []),
          ],
        },
      ],
    });
    ed.commands.focus("end");
  }

  it.each([
    { label: "adjacent @Role#", trailingText: "" },
    { label: "@Role # after a space", trailingText: " " },
  ])("does not stack the issue picker over the tier picker ($label)", async ({ trailingText }) => {
    const ed = await mountEditor();
    seedMention(ed, { id: "role-1", label: "Reviewer", type: "agent" }, trailingText);
    typeIntoEditor(ed, "#");

    await vi.waitFor(() => {
      expect(document.querySelector('[data-kind="tier"]')).not.toBeNull();
    });
    expect(document.querySelector('[data-kind="issue-hash-mention"]')).toBeNull();
  });

  it("still opens the issue picker after a plain Agent or member mention", async () => {
    const ed = await mountEditor();
    seedMention(ed, { id: "agent-1", label: "Helper", type: "agent" }, " ");
    typeIntoEditor(ed, "#");

    await vi.waitFor(() => {
      expect(document.querySelector('[data-kind="issue-hash-mention"]')).not.toBeNull();
    });
    expect(document.querySelector('[data-kind="tier"]')).toBeNull();
  });

  it("places ranked searchIssues results ahead of cached list issues", async () => {
    vi.mocked(searchIssues).mockResolvedValueOnce({
      issues: [
        makeIssue("iss-fresh", "MUL-10999", "Fresh search fix"),
      ],
      total: 1,
    } as never);
    const ed = await mountEditor([
      makeIssue("iss-old", "MUL-10001", "Old cached search item"),
    ]);

    typeIntoEditor(ed, "#search");

    await vi.waitFor(() => {
      const options = Array.from(
        document.querySelectorAll('[data-kind="issue-hash-mention"] [role="option"]'),
      ).map((el) => el.textContent ?? "");
      expect(options[0]).toContain("MUL-10999");
      expect(options[1]).toContain("MUL-10001");
    });
  });
});
