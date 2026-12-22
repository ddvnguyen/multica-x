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
        allowed_agent_ids: ["agent-1"],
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
      { id: "agent-1", name: "Scout" },
      { id: "role-1", name: "Reviewer Role", subtype: "role" },
    ],
  }),
}));

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "ws1",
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
  const bundles: Record<string, unknown> = { moct };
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
    state.policyCalls = [];
  });

  it("mounts the workspace thread by default in thread variant", async () => {
    renderPage();
    const detail = await screen.findByTestId("issue-detail");
    expect(detail).toHaveAttribute("data-issue-id", "issue-ws");
    expect(detail).toHaveAttribute("data-variant", "thread");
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

  it("policy popover lists agents and roles (no squads) and toggles when editable", async () => {
    renderPage();
    await screen.findByTestId("issue-detail");
    fireEvent.click(await screen.findByText("Allowed agents"));
    expect(await screen.findByText("Scout")).toBeTruthy();
    expect(await screen.findByText("Reviewer Role")).toBeTruthy();
    expect(await screen.findByText("Role")).toBeTruthy();

    const scoutCheckbox = document.querySelector('[data-slot="checkbox"]')!;
    expect(scoutCheckbox).toHaveAttribute("aria-checked", "true");
    fireEvent.click(scoutCheckbox);
    await waitFor(() => expect(state.policyCalls.length).toBe(1));
    expect(state.policyCalls[0]).toEqual({
      threadId: "thread-ws",
      allowedAgentIds: [],
    });
  });

  it("policy popover is read-only when can_manage is false", async () => {
    state.canManage = false;
    renderPage();
    await screen.findByTestId("issue-detail");
    fireEvent.click(await screen.findByText("Allowed agents"));
    expect(
      await screen.findByText("Only workspace owners and admins can change who may be triggered."),
    ).toBeTruthy();
    expect(await screen.findByText("Scout")).toBeTruthy();
    const scoutCheckbox = document.querySelector('[data-slot="checkbox"]')!;
    expect(scoutCheckbox).toHaveAttribute("data-disabled");
  });
});
