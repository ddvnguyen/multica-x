/**
 * M-885 review fix: an A2UI action fired inside a reply (or a nested reply)
 * must prefill the thread ROOT's reply draft — the only ReplyInput key
 * (`reply:${issueId}:${rootId}`) a composer listens to — and never auto-submit.
 */
import { describe, it, expect, vi, beforeEach } from "vitest";
import { fireEvent, within } from "@testing-library/react";
import { forwardRef, type ComponentProps, type ReactNode, type Ref } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { TimelineEntry } from "@multica/core/types";
import { useCommentDraftStore } from "@multica/core/issues/stores";
import { renderWithI18n } from "../../test/i18n";
import { useA2uiActionHandler } from "../../rich-content/a2ui/action-context";
import type { A2uiUserAction } from "../../rich-content/a2ui/schema";

const A2UI_REPLY_PROBE_CONTENT = "A2UI reply action probe";
const A2UI_REPLY_PROBE_ACTION: A2uiUserAction = {
  name: "submit",
  surfaceId: "surface-reply",
  sourceComponentId: "probe",
  timestamp: "2026-12-24T00:00:00.000Z",
  context: { ticket: "M-885" },
  userMessage: "Re-run AC2",
};

vi.mock("@multica/core/permissions", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/permissions")>()),
  useIsGuest: () => false,
}));

vi.mock("@multica/core/api", () => ({
  api: { uploadFile: vi.fn() },
  dispatchReasonCode: () => undefined,
  errorCode: (error: unknown) =>
    typeof error === "object" && error !== null && "body" in error
      ? (error as { body?: { code?: string } }).body?.code
      : undefined,
}));

vi.mock("../../navigation", () => ({
  useNavigation: () => ({
    push: vi.fn(),
    pathname: "/acme/issues",
    getShareableUrl: (p: string) => `https://app.example${p}`,
  }),
}));

vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({ getActorName: () => "Ada" }),
}));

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
  ...(await vi.importActual<typeof import("../../editor/use-upload-gate")>(
    "../../editor/use-upload-gate",
  )),
  ...(await vi.importActual<typeof import("../../editor/use-lazy-editor")>(
    "../../editor/use-lazy-editor",
  )),
  ...(await vi.importActual<typeof import("../../editor/use-composer-submit")>(
    "../../editor/use-composer-submit",
  )),
  useEditorUpload: () => ({ uploadWithToast: vi.fn(), upload: vi.fn(), uploading: false }),
  useFileDropZone: () => ({ isDragOver: false, dropZoneProps: {} }),
  FileDropOverlay: () => null,
  // A reply whose body is the probe renders a control inside whatever
  // A2uiActionProvider wraps its row, so the test can fire one userAction.
  ReadonlyContent: function MockReadonlyContent({ content }: { content: string }) {
    const onAction = useA2uiActionHandler();
    if (content === A2UI_REPLY_PROBE_CONTENT) {
      return (
        <button type="button" onClick={() => onAction?.(A2UI_REPLY_PROBE_ACTION)}>
          Run reply A2UI action
        </button>
      );
    }
    return <div>{content}</div>;
  },
  Attachment: () => null,
  AttachmentDownloadProvider: ({ children }: { children: ReactNode }) => <>{children}</>,
  ContentEditor: forwardRef(function MockContentEditor(
    { ariaLabel, placeholder, defaultValue }: {
      ariaLabel?: string;
      placeholder?: string;
      defaultValue?: string;
    },
    ref: Ref<unknown>,
  ) {
    return (
      <textarea
        aria-label={ariaLabel}
        ref={ref as Ref<HTMLTextAreaElement>}
        data-testid="editor"
        defaultValue={defaultValue}
        placeholder={placeholder}
      />
    );
  }),
}));

import { CommentCard } from "./comment-card";

const entry: TimelineEntry = {
  id: "comment-1",
  issue_id: "issue-1",
  parent_id: null,
  actor_type: "member",
  actor_id: "user-1",
  content: "Original body",
  type: "comment",
  created_at: "2026-07-01T00:00:00Z",
  updated_at: "2026-07-01T00:00:00Z",
  revision: 7,
  attachments: [],
  reactions: [],
} as unknown as TimelineEntry;

const probeReply = (id: string, parentId: string): TimelineEntry =>
  ({
    ...entry,
    id,
    parent_id: parentId,
    actor_type: "agent",
    actor_id: "agent-1",
    content: A2UI_REPLY_PROBE_CONTENT,
  }) as unknown as TimelineEntry;

function renderCard(overrides: Partial<ComponentProps<typeof CommentCard>> = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return renderWithI18n(
    <QueryClientProvider client={qc}>
      <CommentCard
        issueId="issue-1"
        entry={entry}
        replies={[]}
        currentUserId="user-1"
        onReply={vi.fn().mockResolvedValue(true)}
        onEdit={vi.fn().mockResolvedValue(undefined)}
        onDelete={vi.fn()}
        onToggleReaction={vi.fn()}
        {...overrides}
      />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  useCommentDraftStore.setState({ drafts: {} });
});

describe("comment thread — A2UI action prefill", () => {
  it("writes a reply's A2UI action to the thread root's reply draft", async () => {
    const { container } = renderCard({ replies: [probeReply("agent-child", "comment-1")] });
    const row = container.querySelector<HTMLElement>(
      '[data-comment-content="agent-child"]',
    )!;
    fireEvent.click(within(row).getByRole("button", { name: "Run reply A2UI action" }));
    const store = useCommentDraftStore.getState();
    expect(store.getDraft("reply:issue-1:comment-1")).toBe("Re-run AC2");
    expect(store.drafts["reply:issue-1:agent-child"]).toBeUndefined();
  });

  it("still targets the thread root for a nested reply whose parent_id is another reply", async () => {
    const { container } = renderCard({
      replies: [
        probeReply("agent-child", "comment-1"),
        probeReply("agent-grandchild", "agent-child"),
      ],
    });
    const row = container.querySelector<HTMLElement>(
      '[data-comment-content="agent-grandchild"]',
    )!;
    fireEvent.click(within(row).getByRole("button", { name: "Run reply A2UI action" }));
    const store = useCommentDraftStore.getState();
    expect(store.getDraft("reply:issue-1:comment-1")).toBe("Re-run AC2");
    expect(store.drafts["reply:issue-1:agent-child"]).toBeUndefined();
    expect(store.drafts["reply:issue-1:agent-grandchild"]).toBeUndefined();
  });
});
