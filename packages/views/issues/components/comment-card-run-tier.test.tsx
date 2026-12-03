// @vitest-environment jsdom

import { describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { forwardRef, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { TimelineEntry } from "@multica/core/types";
import { renderWithI18n } from "../../test/i18n";

// M-683: a comment's tier/model must render from the read-time stamp the
// server hydrates onto the entry, before (and without) the issue-tasks cache.
// These tests keep that cache empty and the tier catalog cold on purpose.

vi.mock("@multica/core/api", () => ({
  api: { uploadFile: vi.fn() },
  dispatchReasonCode: () => undefined,
  errorCode: () => undefined,
}));

vi.mock("../../navigation", () => ({
  useNavigation: () => ({
    push: vi.fn(),
    pathname: "/acme/issues",
    getShareableUrl: (p: string) => `https://app.example${p}`,
  }),
}));

vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({
    getActorName: (_type: string, id: string) => (id === "agent-1" ? "Architect Role" : "Ada"),
  }),
}));

// useWorkspaceId derives from the URL slug context, which this test does not
// mount. Pin it so the comment header's workspace-scoped reads resolve.
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws" }));
vi.mock("@multica/core/auth", () => {
  const state = { user: { id: "user-1" } };
  return {
    useAuthStore: Object.assign(
      (selector?: (s: typeof state) => unknown) => (selector ? selector(state) : state),
      { getState: () => state },
    ),
  };
});

// Cold caches: no tier rows, no tasks, and no runtime catalog lookup beyond
// the one that names the opaque model id.
vi.mock("@multica/core/workspace/queries", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/workspace/queries")>();
  return {
    ...actual,
    modelTiersOptions: () => ({
      queryKey: ["workspaces", "ws", "tiers"],
      queryFn: async () => [],
    }),
  };
});

vi.mock("@multica/core/issues/queries", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/issues/queries")>();
  return {
    ...actual,
    issueTasksOptions: (issueId: string) => ({
      queryKey: ["issues", "tasks", issueId],
      queryFn: async () => [],
    }),
  };
});

vi.mock("@multica/core/runtimes", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/runtimes")>();
  return {
    ...actual,
    runtimeModelsOptions: () => ({
      queryKey: ["runtime-models", "rt-freebuff"],
      queryFn: async () => ({ models: [{ id: "m-8db1ccbba6", label: "DeepSeek V4.1 Flash" }] }),
    }),
  };
});

vi.mock("./ask-plan-panel", () => ({
  ThreadAskCards: () => null,
}));

vi.mock("../../common/actor-avatar", () => ({
  ActorAvatar: () => null,
}));

vi.mock("../hooks/use-comment-trigger-preview", () => ({
  useCommentTriggerPreview: () => ({ agents: [], blocked: [] }),
}));

vi.mock("../../editor", async () => ({
  ...(await vi.importActual<typeof import("../../editor/use-upload-gate")>("../../editor/use-upload-gate")),
  ...(await vi.importActual<typeof import("../../editor/use-lazy-editor")>("../../editor/use-lazy-editor")),
  ...(await vi.importActual<typeof import("../../editor/use-composer-submit")>("../../editor/use-composer-submit")),
  useEditorUpload: () => ({ uploadWithToast: vi.fn(), upload: vi.fn(), uploading: false }),
  useFileDropZone: () => ({ isDragOver: false, dropZoneProps: {} }),
  FileDropOverlay: () => null,
  ReadonlyContent: ({ content }: { content: string }) => <div>{content}</div>,
  Attachment: () => null,
  AttachmentDownloadProvider: ({ children }: { children: ReactNode }) => <>{children}</>,
  ContentEditor: forwardRef(function MockContentEditor() {
    return <textarea data-testid="editor" />;
  }),
}));

import { CommentCard } from "./comment-card";

function agentComment(id: string, parentId: string | null): TimelineEntry {
  return {
    type: "comment",
    id,
    actor_type: "agent",
    actor_id: "agent-1",
    actor_name: "Architect Role",
    content: `body ${id}`,
    parent_id: parentId,
    comment_type: "comment",
    reactions: [],
    attachments: [],
    created_at: "2026-09-11T07:00:00Z",
    updated_at: "2026-09-11T07:00:00Z",
    revision: 1,
    source_task_id: "task-1",
    source_tier_id: "tier-fast",
    source_tier_name: "fast",
    source_model_override: "m-8db1ccbba6",
    source_runtime_id: "rt-freebuff",
  };
}

function renderThread(root: TimelineEntry, replies: TimelineEntry[]) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return renderWithI18n(
    <QueryClientProvider client={qc}>
      <CommentCard
        issueId="issue-1"
        entry={root}
        replies={replies}
        currentUserId="user-1"
        onReply={vi.fn().mockResolvedValue(true)}
        onEdit={vi.fn().mockResolvedValue(undefined)}
        onDelete={vi.fn()}
        onToggleReaction={vi.fn()}
        onCopyLink={vi.fn()}
        onCreateSubIssue={vi.fn()}
        onResolveToggle={vi.fn()}
      />
    </QueryClientProvider>,
  );
}

describe("CommentCard — run tier stamp (M-683)", () => {
  it("names the tier and model from the hydrated stamp with a cold task cache", async () => {
    renderThread(agentComment("root", null), []);

    // Author name keeps the M-660 `Name[tier]` form, sourced from the stamp
    // because issueTasksOptions has not resolved a run.
    expect(await screen.findByText("Architect Role[fast]")).toBeTruthy();
    // The compact indicator shows the concrete model behind the opaque id.
    expect(await screen.findByText("fast · DeepSeek V4.1 Flash")).toBeTruthy();
  });

  it("stamps a reply header too, not only the thread root", async () => {
    renderThread(agentComment("root", null), [agentComment("reply", "root")]);

    const names = await screen.findAllByText("Architect Role[fast]");
    expect(names).toHaveLength(2);
    const stamps = await screen.findAllByText("fast · DeepSeek V4.1 Flash");
    expect(stamps).toHaveLength(2);
  });
});
