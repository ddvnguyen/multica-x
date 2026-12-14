import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  items: [] as any[],
  detail: null as any,
  agents: [] as any[],
  working: [] as any[],
  patches: [] as any[],
  pushes: [] as string[],
  listCalls: [] as any[],
}));

vi.mock("@tanstack/react-query", async () => {
  const actual = await vi.importActual<typeof import("@tanstack/react-query")>(
    "@tanstack/react-query",
  );
  return {
    ...actual,
    useQueryClient: () => ({ invalidateQueries: vi.fn(async () => undefined) }),
    useQuery: (options: { queryKey: unknown[] }) => {
      const [head] = options.queryKey as [string];
      if (head === "feedback") {
        return { data: { items: state.items }, isLoading: false, refetch: vi.fn(async () => undefined) };
      }
      if (head === "feedback-detail") return { data: state.detail };
      if (head === "agents") return { data: state.agents };
      return { data: state.working };
    },
  };
});

vi.mock("@multica/core/api", () => ({
  api: {
    listFeedback: async (params: unknown) => {
      state.listCalls.push(params);
      return { items: state.items };
    },
    getFeedback: async () => state.detail,
    patchFeedback: async (id: string, body: unknown) => {
      state.patches.push({ id, body });
      return { id };
    },
    listAgents: async () => state.agents,
  },
}));

vi.mock("@multica/core/agents", () => ({
  workspaceWorkingAgentsOptions: (...args: unknown[]) => ({ queryKey: ["working-agents", ...args] }),
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "ws-1", slug: "acme" }),
  paths: {
    workspace: (slug: string) => ({
      issueDetail: (ref: string) => `/${slug}/issues/${ref}`,
    }),
  },
  issueRouteRef: (issue: { identifier?: string | null; id: string }) => issue.identifier || issue.id,
}));

vi.mock("@multica/core/workspace/avatar-url", () => ({
  resolvePublicFileUrl: (url: string | null | undefined) =>
    url ? `https://api.example.test${url}` : null,
}));

vi.mock("../../navigation", () => ({
  useNavigation: () => ({ push: (path: string) => state.pushes.push(path) }),
}));

vi.mock("../../i18n", () => ({
  useLocale: () => "en",
  useT: () => ({
    t: (selector: (keys: Record<string, Record<string, string>>) => string) => {
      const resources = {
        page: {
          title: "Reports",
          filter_status: "Status",
          filter_all: "All",
          filter_type: "Type",
          filter_severity: "Severity",
          filter_mine: "Mine",
          status_new: "New",
          status_triaged: "Triaged",
          status_dismissed: "Dismissed",
          assignee: "Assignee",
          agent_running: "Agent running",
          loading: "Loading…",
          empty: "No reports.",
        },
        detail: {
          title: "Report detail",
          close: "Close",
          screenshot_alt: "Report screenshot",
          host: "Host",
          client_logs: "Client logs",
          log_source: "Source",
          log_message: "Message",
          recent_calls: "Recent calls",
        },
        actions: {
          open_issue: "Open issue",
          file_card: "File card",
          dismiss: "Dismiss",
          mark_triaged: "Mark triaged",
        },
      };
      return selector(resources);
    },
  }),
}));

import { ReportsPage } from "./reports-page";

function item(overrides: Record<string, unknown> = {}) {
  return {
    id: "fb-1",
    user_id: "user-1",
    message: "the island crashed on route change",
    status: "new",
    type: "mmx",
    severity: "high",
    created_at: new Date(Date.now() - 3600_000).toISOString(),
    has_screenshot: false,
    host: { host: "dsh", version: "0.4.2" },
    ...overrides,
  };
}

beforeEach(() => {
  cleanup();
  state.items = [item()];
  state.detail = null;
  state.agents = [];
  state.working = [];
  state.patches = [];
  state.pushes = [];
  state.listCalls = [];
});

describe("ReportsPage", () => {
  it("offers status pills and toggles the pressed one", () => {
    render(<ReportsPage />);

    const all = screen.getByRole("button", { name: "All" });
    expect(all.getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: "Triaged" }));

    expect(screen.getByRole("button", { name: "Triaged" }).getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByRole("button", { name: "All" }).getAttribute("aria-pressed")).toBe("false");
  });

  it("shows the host badge, the assignee and the running dot of a linked card", () => {
    state.items = [
      item({
        issue_id: "issue-1",
        issue_identifier: "MUL-7",
        issue_status: "in_progress",
        issue_assignee_id: "agent-1",
        issue_assignee_type: "agent",
      }),
    ];
    state.agents = [{ id: "agent-1", name: "Engineer" }];
    state.working = [{ id: "agent-1", issue_ids: ["issue-1"] }];

    render(<ReportsPage />);

    expect(screen.getByText("dsh · 0.4.2")).not.toBeNull();
    expect(screen.getByText("MUL-7 · in_progress")).not.toBeNull();
    expect(screen.getByText("Engineer")).not.toBeNull();
    expect(screen.getByRole("img", { name: "Agent running" })).not.toBeNull();
  });

  it("keeps a card from an idle agent free of the running dot", () => {
    state.items = [
      item({
        issue_id: "issue-1",
        issue_identifier: "MUL-7",
        issue_assignee_id: "agent-1",
        issue_assignee_type: "agent",
      }),
    ];
    state.agents = [{ id: "agent-1", name: "Engineer" }];
    state.working = [{ id: "agent-1", issue_ids: ["issue-9"] }];

    render(<ReportsPage />);

    expect(screen.getByText("Engineer")).not.toBeNull();
    expect(screen.queryByRole("img", { name: "Agent running" })).toBeNull();
  });

  it("opens the card in the workspace it lives in, not the reporter's", () => {
    state.items = [item({ issue_identifier: "MUL-7", issue_workspace_slug: "triage-hub" })];
    state.detail = item({
      issue_id: "issue-1",
      issue_identifier: "MUL-7",
      issue_workspace_slug: "triage-hub",
      metadata: {},
    });

    render(<ReportsPage />);
    fireEvent.click(screen.getByText("the island crashed on route change"));
    fireEvent.click(screen.getByRole("button", { name: "Open issue" }));

    expect(state.pushes).toEqual(["/triage-hub/issues/MUL-7"]);
  });

  it("falls back to the reporter's workspace slug when the card reports none", () => {
    state.items = [item({ issue_identifier: "MUL-7" })];
    state.detail = item({ issue_id: "issue-1", issue_identifier: "MUL-7", metadata: {} });

    render(<ReportsPage />);
    fireEvent.click(screen.getByText("the island crashed on route change"));
    fireEvent.click(screen.getByRole("button", { name: "Open issue" }));

    expect(state.pushes).toEqual(["/acme/issues/MUL-7"]);
  });

  it("dismisses a report from the drawer", () => {
    state.items = [item()];
    state.detail = item({ metadata: {} });

    render(<ReportsPage />);
    fireEvent.click(screen.getByText("the island crashed on route change"));
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));

    expect(state.patches).toEqual([{ id: "fb-1", body: { action: "dismiss" } }]);
  });

  it("resolves the screenshot URL and renders it inside a shadow root", () => {
    state.items = [item()];
    state.detail = item({
      metadata: {},
      has_screenshot: true,
      screenshot_url: "/api/feedback/fb-1/screenshot?sig=abc",
    });

    const host = document.createElement("div");
    document.body.appendChild(host);
    const shadow = host.attachShadow({ mode: "open" });
    const mount = document.createElement("div");
    shadow.appendChild(mount);

    render(<ReportsPage />, { container: mount });

    fireEvent.click(within(shadow as unknown as HTMLElement).getByText("the island crashed on route change"));

    const img = within(shadow as unknown as HTMLElement).getByAltText("Report screenshot");
    expect(img.getAttribute("src")).toBe("https://api.example.test/api/feedback/fb-1/screenshot?sig=abc");
  });

  it("renders the client log table and recent calls when a report carried them", () => {
    state.items = [item()];
    state.detail = item({
      metadata: {
        client_logs: {
          errors: [{ at: 1, source: "console.error", message: "island exploded" }],
          api: [{ method: "POST", path: "/api/workspace", status: 500 }],
        },
      },
    });

    render(<ReportsPage />);
    fireEvent.click(screen.getByText("the island crashed on route change"));

    expect(screen.getByText("island exploded")).not.toBeNull();
    expect(screen.getByText("/api/workspace")).not.toBeNull();
    expect(screen.getByText("500")).not.toBeNull();
  });

  it("filters to the reporter's own reports", () => {
    render(<ReportsPage />);

    fireEvent.click(screen.getByRole("checkbox"));

    expect(screen.getByRole("checkbox")).toHaveProperty("checked", true);
  });

  it("shows the empty state when there are no reports", () => {
    state.items = [];

    render(<ReportsPage />);

    expect(screen.getByText("No reports.")).not.toBeNull();
  });
});
