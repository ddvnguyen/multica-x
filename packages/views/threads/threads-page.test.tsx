// @vitest-environment jsdom

import { describe, expect, it, vi, beforeEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { ThreadsPage } from "./threads-page";

/**
 * The Threads page (M-1062) against stubbed reads: it owns scope parsing
 * (`?project=<id>`, absent = Workspace), mounts the shared IssueDetail in
 * `variant="thread"` with the scope/policy header, and never renders an
 * empty thread on a failed resolve. The resolver/policy transports are
 * tested server-side; the popover wiring (read-only vs editable, agents
 * and roles only) is asserted here.
 */

const state = vi.hoisted(() => ({
  search: "",
  canManage: true,
  failResolve: false,
  allowed: ["agent-1"],
  policyCalls: [] as Array<{ threadId: string; allowedAgentIds: string[] }>,
}));

const THREADS: Record<string, { id: string; issue_id: string; project_id: string | null }> = {
  workspace: { id: "thread-ws", issue_id: "issue-ws", project_id: null },
  p1: { id: "thread-p1", issue_id: "issue-p1", project_id: "p1" },
};

vi.mock("@multica/core/threads", () => ({
  threadResolveOptions: (_wsId: string, projectId: string | null) => ({
    queryKey: ["mmx-threads", _wsId, "resolve", projectId],
    queryFn: async () => {
      if (state.failResolve) throw new Error("resolve failed");
      const base = THREADS[projectId ?? "workspace"]!;
      return {
        ...base,
        workspace_id: "ws1",
        allowed_agent_ids: state.allowed,
        can_manage: state.canManage,
      };
    },
  }),
  useUpdateThreadPolicy: () => ({
    mutate: (input: { threadId: string; allowedAgentIds: string[] }) => {
      state.policyCalls.push(input);
    },
    isPending: false,
  }),
}));

vi.mock("@multica/core/projects/queries", () => ({
  projectListOptions: (wsId: string) => ({
    queryKey: ["projects", wsId],
    queryFn: async () => [{ id: "p1", title: "Proj One" }],
  }),
}));

vi.mock("@multica/core/workspace/queries", () => ({
  agentListOptions: (wsId: string) => ({
    queryKey: ["agents", wsId],
    queryFn: async () => [
      { id: "agent-1", name: "Scout", runtime_id: "rt1", runtime_bound: true },
      { id: "role-1", name: "Reviewer Role", subtype: "role", runtime_bound: false },
      { id: "agent-old", name: "Archived Bot", runtime_id: "rt1", runtime_bound: true, archived_at: "2026-01-01T00:00:00Z" },
      { id: "agent-nort", name: "Unbound Bot", runtime_id: "", runtime_bound: false },
    ],
  }),
}));

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "ws1",
}));

vi.mock("@multica/core/agents", () => ({
  useAgentRoleTypeEnabled: () => true,
  isAgentRunnable: (a: { subtype?: string; runtime_bound?: boolean }) =>
    a.subtype === "role" || a.runtime_bound === true,
}));

vi.mock("../common/actor-avatar", () => ({
  ActorAvatar: ({ actorId }: { actorId: string }) => <span data-avatar={actorId} />,
}));

vi.mock("../navigation", async () => {
  const { useSyncExternalStore } = await import("react");
  const subscribe = () => () => undefined;
  return {
    useNavigation: () => ({
      pathname: "/acme/threads",
      searchParams: new URLSearchParams(state.search),
      hash: "",
      push: vi.fn(),
      replace: vi.fn(),
    }),
    useSyncExternalStore,
    subscribe,
  };
});

vi.mock("../issues/components", () => ({
  IssueDetail: ({ issueId, variant, threadHeader }: {
    issueId: string;
    variant?: string;
    threadHeader?: ReactNode;
  }) => (
    <div data-testid="issue-detail" data-issue-id={issueId} data-variant={variant}>
      {threadHeader}
    </div>
  ),
}));

vi.mock("../i18n", async () => {
  const moct = (await import("../locales/en/moct.json")).default;
  const issues = (await import("../locales/en/issues.json")).default;
  const bundles: Record<string, unknown> = { moct, issues };
  return {
    useT: (namespace: string) => ({
      t: (select: (bundle: Record<string, unknown>) => string) =>
        select(bundles[namespace] as Record<string, unknown>),
    }),
  };
});

function renderPage() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <ThreadsPage />
    </QueryClientProvider>,
  );
}

describe("ThreadsPage", () => {
  beforeEach(() => {
    state.search = "";
    state.canManage = true;
    state.failResolve = false;
    state.allowed = ["agent-1"];
    state.policyCalls = [];
  });

  it("mounts the workspace thread by default in thread variant", async () => {
    renderPage();
    const detail = await screen.findByTestId("issue-detail");
    expect(detail).toHaveAttribute("data-issue-id", "issue-ws");
    expect(detail).toHaveAttribute("data-variant", "thread");
    // One header bar: the title is rendered once, inside the thread header.
    expect(screen.getAllByRole("heading", { name: "Threads" })).toHaveLength(1);
  });

  it("resolves the project thread from ?project=", async () => {
    state.search = "project=p1";
    renderPage();
    const detail = await screen.findByTestId("issue-detail");
    expect(detail).toHaveAttribute("data-issue-id", "issue-p1");
  });

  it("shows an error with retry instead of an empty thread when resolve fails", async () => {
    state.failResolve = true;
    renderPage();
    expect(await screen.findByText("Thread could not be loaded")).toBeTruthy();
    expect(screen.queryByTestId("issue-detail")).toBeNull();
  });

  it("policy picker lists runnable agents and roles in groups, hides archived and unbound agents, no squads", async () => {
    renderPage();
    await screen.findByTestId("issue-detail");
    fireEvent.click(await screen.findByText("Allowed agents"));
    expect(await screen.findByText("Scout")).toBeTruthy();
    expect(await screen.findByText("Reviewer Role")).toBeTruthy();
    expect(await screen.findByText("Agents")).toBeTruthy();
    expect(await screen.findByText("Roles")).toBeTruthy();
    expect(screen.queryByText("Archived Bot")).toBeNull();
    expect(screen.queryByText("Unbound Bot")).toBeNull();

    // Scout is allowed (checked); clicking it removes it from the policy.
    fireEvent.click(screen.getByText("Scout"));
    await waitFor(() => expect(state.policyCalls.length).toBe(1));
    expect(state.policyCalls[0]).toEqual({
      threadId: "thread-ws",
      allowedAgentIds: [],
    });
  });

  it("drops an archived agent from the saved policy so the save is not rejected", async () => {
    state.allowed = ["agent-1", "agent-old"];
    renderPage();
    await screen.findByTestId("issue-detail");
    fireEvent.click(await screen.findByText("Allowed agents"));
    fireEvent.click(await screen.findByText("Reviewer Role"));
    await waitFor(() => expect(state.policyCalls.length).toBe(1));
    expect(state.policyCalls[0]).toEqual({
      threadId: "thread-ws",
      allowedAgentIds: ["agent-1", "role-1"],
    });
  });

  it("policy picker is read-only when can_manage is false", async () => {
    state.canManage = false;
    renderPage();
    await screen.findByTestId("issue-detail");
    fireEvent.click(await screen.findByText("Allowed agents"));
    expect(
      await screen.findByText("Only workspace owners and admins can change who may be triggered."),
    ).toBeTruthy();
    const scout = (await screen.findByText("Scout")).closest("button")!;
    expect(scout).toBeDisabled();
    fireEvent.click(scout);
    expect(state.policyCalls.length).toBe(0);
  });
});
