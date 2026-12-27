// @vitest-environment jsdom

import { describe, expect, it, vi, beforeEach } from "vitest";
import { act, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { configStore } from "@multica/core/config";
import {
  MMX_ASK_PLAN_FLAG,
  MMX_DECISIONS_FLAG,
  MMX_TIERS_FLAG,
} from "@multica/core/feature-flags";
import type { Issue, TimelineEntry } from "@multica/core/types";
import { renderWithI18n } from "../../../test/i18n";

const { decisionRecordsFetcher, tasksFetcher } = vi.hoisted(() => ({
  decisionRecordsFetcher: vi.fn(async () => [
    {
      id: "dec-1",
      issue_id: "issue-1",
      comment_id: "comment-1",
      decided: "Use Tier-3 seams",
      scope: "issue",
      created_at: "2026-12-27T00:00:00Z",
    },
  ]),
  tasksFetcher: vi.fn(async () => []),
}));

vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));

vi.mock("@multica/core/issues/queries", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/issues/queries")>();
  return {
    ...actual,
    issueDecisionRecordsOptions: (wsId: string, issueId: string) => ({
      queryKey: ["workspaces", wsId, "issues", issueId, "decision-records"],
      queryFn: decisionRecordsFetcher,
    }),
    issueTasksOptions: (issueId: string) => ({
      queryKey: ["issues", "tasks", issueId],
      queryFn: tasksFetcher,
    }),
  };
});

vi.mock("../ask-plan-panel", () => ({
  AskPlanPanel: ({ issueId }: { issueId: string }) => (
    <div data-testid="mock-ask-plan-panel">{issueId}</div>
  ),
  ThreadAskCards: ({ issueId, commentId }: { issueId: string; commentId: string }) => (
    <div data-testid="mock-thread-ask-cards">{`${issueId}:${commentId}`}</div>
  ),
}));

vi.mock("../open-questions-section", () => ({
  OpenQuestionsSection: ({ issueId }: { issueId: string }) => (
    <div data-testid="mock-open-questions">{issueId}</div>
  ),
}));

vi.mock("../tier-badge", () => ({
  TierBadge: ({ tierName, tierId }: { tierName?: string; tierId?: string }) => (
    <span data-testid="mock-tier-badge">{tierName ?? tierId}</span>
  ),
}));

import { CommentMmxAskSlot, CommentMmxTierBadge } from "./comment-card-mmx";
import {
  IssueDetailMmxAskPlanSlot,
  IssueDetailMmxDecisionsSection,
  IssueDetailMmxOpenQuestionsSlot,
} from "./issue-detail-slots";
import { useIssueDetailMmxTierProps } from "./use-issue-detail-mmx";

function makeClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

const agentEntry: TimelineEntry = {
  type: "comment",
  id: "comment-1",
  actor_type: "agent",
  actor_id: "agent-1",
  actor_name: "Engineer Role",
  content: "Done",
  parent_id: null,
  comment_type: "comment",
  reactions: [],
  attachments: [],
  created_at: "2026-12-27T00:00:00Z",
  updated_at: "2026-12-27T00:00:00Z",
  revision: 1,
  source_task_id: "task-1",
  source_tier_id: "tier-fast",
  source_tier_name: "fast",
};

const issueWithTier = {
  id: "issue-1",
  latest_run: { tier_id: "tier-fast", tier_name: "fast" },
} as unknown as Issue;

function TierPropsProbe({ issue }: { issue: Issue | null }) {
  const { mmxTiersEnabled, lockedTierProps, assigneeTierProps } = useIssueDetailMmxTierProps(issue);
  return (
    <pre data-testid="tier-props">
      {JSON.stringify({ mmxTiersEnabled, lockedTierProps, assigneeTierProps })}
    </pre>
  );
}

beforeEach(() => {
  configStore.setState({ featureFlags: {} });
  decisionRecordsFetcher.mockClear();
  tasksFetcher.mockClear();
});

describe("MMX views seam slots — feature flag off-state gating (M-965 S3)", () => {
  it("CommentMmxTierBadge renders by default and hides + skips task query when mmx_tiers is off", () => {
    const qc = makeClient();
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <CommentMmxTierBadge issueId="issue-1" entry={agentEntry} />
      </QueryClientProvider>,
    );
    expect(screen.getByTestId("mock-tier-badge").textContent).toBe("fast");
    expect(tasksFetcher).toHaveBeenCalledTimes(1);

    tasksFetcher.mockClear();
    act(() => {
      configStore.setState({ featureFlags: { [MMX_TIERS_FLAG]: false } });
    });
    rerender(
      <QueryClientProvider client={makeClient()}>
        <CommentMmxTierBadge issueId="issue-1" entry={agentEntry} />
      </QueryClientProvider>,
    );
    expect(screen.queryByTestId("mock-tier-badge")).toBeNull();
    expect(tasksFetcher).not.toHaveBeenCalled();
  });

  it("useIssueDetailMmxTierProps passes tier props by default and strips them when mmx_tiers is off", () => {
    const { rerender } = render(<TierPropsProbe issue={issueWithTier} />);
    expect(JSON.parse(screen.getByTestId("tier-props").textContent ?? "{}")).toEqual({
      mmxTiersEnabled: true,
      lockedTierProps: { tierId: "tier-fast", tierName: "fast" },
      assigneeTierProps: { tierPick: true, tierId: "tier-fast", tierName: "fast" },
    });

    act(() => {
      configStore.setState({ featureFlags: { [MMX_TIERS_FLAG]: false } });
    });
    rerender(<TierPropsProbe issue={issueWithTier} />);
    expect(JSON.parse(screen.getByTestId("tier-props").textContent ?? "{}")).toEqual({
      mmxTiersEnabled: false,
      lockedTierProps: {},
      assigneeTierProps: { tierPick: false },
    });
  });

  it("CommentMmxAskSlot, IssueDetailMmxAskPlanSlot, and IssueDetailMmxOpenQuestionsSlot honor mmx_ask_plan", () => {
    const { rerender } = render(
      <>
        <CommentMmxAskSlot issueId="issue-1" commentId="comment-1" />
        <IssueDetailMmxAskPlanSlot issueId="issue-1" />
        <IssueDetailMmxOpenQuestionsSlot issueId="issue-1" />
      </>,
    );
    expect(screen.getByTestId("mock-thread-ask-cards")).toBeTruthy();
    expect(screen.getByTestId("mock-ask-plan-panel")).toBeTruthy();
    expect(screen.getByTestId("mock-open-questions")).toBeTruthy();

    act(() => {
      configStore.setState({ featureFlags: { [MMX_ASK_PLAN_FLAG]: false } });
    });
    rerender(
      <>
        <CommentMmxAskSlot issueId="issue-1" commentId="comment-1" />
        <IssueDetailMmxAskPlanSlot issueId="issue-1" />
        <IssueDetailMmxOpenQuestionsSlot issueId="issue-1" />
      </>,
    );
    expect(screen.queryByTestId("mock-thread-ask-cards")).toBeNull();
    expect(screen.queryByTestId("mock-ask-plan-panel")).toBeNull();
    expect(screen.queryByTestId("mock-open-questions")).toBeNull();
  });

  it("IssueDetailMmxDecisionsSection renders by default and hides + skips query when mmx_decisions is off or hidden", async () => {
    const qc = makeClient();
    const { unmount } = renderWithI18n(
      <QueryClientProvider client={qc}>
        <IssueDetailMmxDecisionsSection issueId="issue-1" onJumpToComment={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Use Tier-3 seams")).toBeTruthy();
    expect(decisionRecordsFetcher).toHaveBeenCalledTimes(1);
    unmount();

    decisionRecordsFetcher.mockClear();
    configStore.setState({ featureFlags: { [MMX_DECISIONS_FLAG]: false } });
    const offRender = renderWithI18n(
      <QueryClientProvider client={makeClient()}>
        <IssueDetailMmxDecisionsSection issueId="issue-1" onJumpToComment={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(screen.queryByRole("heading")).toBeNull();
    expect(decisionRecordsFetcher).not.toHaveBeenCalled();
    offRender.unmount();

    decisionRecordsFetcher.mockClear();
    configStore.setState({ featureFlags: { [MMX_DECISIONS_FLAG]: true } });
    renderWithI18n(
      <QueryClientProvider client={makeClient()}>
        <IssueDetailMmxDecisionsSection issueId="issue-1" hidden onJumpToComment={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(screen.queryByRole("heading")).toBeNull();
    expect(decisionRecordsFetcher).not.toHaveBeenCalled();
  });
});
