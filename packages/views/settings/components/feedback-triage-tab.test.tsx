import { beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";

// Fixtures the mocked queries serve, keyed by workspace.
const fixtures = vi.hoisted(() => ({
  settings: {
    feedback_triage: {
      enabled: true,
      default_project_id: "proj-triage",
      routes_by_type: { mmx: "proj-triage" },
      triager_type: "agent",
      triager_id: "agent-triage",
      triage_status: "triage",
      target_workspace_id: "ws-triage",
    },
    editable: true,
  } as { feedback_triage: Record<string, unknown>; editable: boolean },
  workspaces: [
    { id: "ws-1", slug: "acme", name: "Acme" },
    { id: "ws-triage", slug: "triage-hub", name: "Triage Hub" },
  ],
  projects: {
    "ws-1": [{ id: "proj-acme", title: "Acme Board" }],
    "ws-triage": [{ id: "proj-triage", title: "Triage Board" }],
  } as Record<string, Array<{ id: string; title: string }>>,
  agents: {
    "ws-1": [{ id: "agent-acme", name: "Acme Bot" }],
    "ws-triage": [{ id: "agent-triage", name: "Triage Bot" }],
  } as Record<string, Array<{ id: string; name: string }>>,
  members: {
    "ws-triage": [{ user_id: "user-9", name: "Rita", email: "rita@example.test" }],
  } as Record<string, Array<{ user_id: string; name: string; email: string }>>,
  requestedKeys: [] as string[],
  updates: [] as Array<{ workspaceId: string; body: unknown }>,
}));

function keyProxy(path: string[] = []): unknown {
  return new Proxy(() => {}, {
    get: (_target, prop) => keyProxy([...path, String(prop)]),
    apply: () => path.join("."),
  });
}

vi.mock("@tanstack/react-query", () => ({
  queryOptions: <T,>(opts: T) => opts,
  useQuery: (opts: { queryKey: unknown[] }) => {
    const key = JSON.stringify(opts.queryKey);
    fixtures.requestedKeys.push(key);
    if (key.includes("feedback-triage-settings")) return { data: fixtures.settings };
    if (key.includes('"workspaces"')) return { data: fixtures.workspaces };
    if (key.includes('"projects"')) {
      const wsId = String((opts.queryKey as unknown[])[1] ?? "");
      return { data: { items: fixtures.projects[wsId] ?? [] } };
    }
    if (key.includes('"feedback-triage"')) {
      const wsId = String((opts.queryKey as unknown[])[1] ?? "");
      return { data: fixtures.agents[wsId] ?? [] };
    }
    if (key.includes('"agents"')) {
      const wsId = String((opts.queryKey as unknown[])[1] ?? "");
      return { data: fixtures.agents[wsId] ?? [] };
    }
    if (key.includes('"members"')) {
      const wsId = String((opts.queryKey as unknown[])[1] ?? "");
      return { data: fixtures.members[wsId] ?? [] };
    }
    return { data: undefined };
  },
  useQueryClient: () => ({ invalidateQueries: vi.fn(async () => undefined) }),
}));

vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "ws-1", slug: "acme", name: "Acme" }),
}));

vi.mock("@multica/core/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/api")>()),
  api: {
    getFeedbackTriageSettings: async () => fixtures.settings,
    updateFeedbackTriageSettings: async (workspaceId: string, body: unknown) => {
      fixtures.updates.push({ workspaceId, body });
      return fixtures.settings;
    },
    listProjects: async () => ({ items: [] }),
    listAgents: async () => [],
    listMembers: async () => [],
    listWorkspaces: async () => fixtures.workspaces,
  },
}));

vi.mock("../../i18n", () => ({
  useT: () => ({
    t: (selector: (keys: unknown) => unknown, params?: Record<string, string>) => {
      const resolved = selector(keyProxy());
      const text = typeof resolved === "function" ? (resolved as () => string)() : String(resolved);
      return params ? `${text}(${Object.values(params).join(",")})` : text;
    },
  }),
}));

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { FeedbackTriageTab } from "./feedback-triage-tab";

// The <select> rendered under a given settings label.
function selectUnder(labelText: string): HTMLSelectElement {
  const label = screen.getByText(labelText);
  const group = label.closest("div");
  if (!group) throw new Error(`no group for label ${labelText}`);
  return within(group as HTMLElement).getByRole("combobox") as HTMLSelectElement;
}

function optionLabels(select: HTMLSelectElement): string[] {
  return Array.from(select.querySelectorAll("option")).map((o) => o.textContent ?? "");
}

beforeEach(() => {
  cleanup();
  fixtures.requestedKeys = [];
  fixtures.updates = [];
  fixtures.settings = {
    feedback_triage: {
      enabled: true,
      default_project_id: "proj-triage",
      routes_by_type: { mmx: "proj-triage" },
      triager_type: "agent",
      triager_id: "agent-triage",
      triage_status: "triage",
      target_workspace_id: "ws-triage",
    },
    editable: true,
  };
});

describe("FeedbackTriageTab", () => {
  it("scopes projects and triagers to the target workspace, not the source one", () => {
    render(<FeedbackTriageTab />);

    expect(fixtures.requestedKeys).toContain(JSON.stringify(["projects", "ws-triage"]));
    expect(fixtures.requestedKeys).toContain(JSON.stringify(["feedback-triage", "ws-triage", "agents"]));

    // The destination project is offered; the source workspace's is not.
    expect(optionLabels(selectUnder("feedback_triage.default_project"))).toEqual([
      "—",
      "Triage Board",
    ]);
    // The saved triager belongs to the destination workspace.
    expect(optionLabels(selectUnder("feedback_triage.triager"))).toContain("Triage Bot");
    expect(optionLabels(selectUnder("feedback_triage.triager"))).not.toContain("Acme Bot");
  });

  it("switching the target workspace re-scopes pickers and clears stale picks", () => {
    render(<FeedbackTriageTab />);

    expect(selectUnder("feedback_triage.default_project").value).toBe("proj-triage");

    fireEvent.change(selectUnder("feedback_triage.target_workspace_id"), {
      target: { value: "" },
    });

    expect(fixtures.requestedKeys).toContain(JSON.stringify(["projects", "ws-1"]));
    expect(optionLabels(selectUnder("feedback_triage.default_project"))).toEqual([
      "—",
      "Acme Board",
    ]);
    // The destination project cannot survive the switch back to the source.
    expect(selectUnder("feedback_triage.default_project").value).toBe("");
    expect(selectUnder("feedback_triage.triager").value).toBe("");
  });

  it("lists workspace members — not agents — when the triager type is user", () => {
    render(<FeedbackTriageTab />);

    fireEvent.change(selectUnder("feedback_triage.triager_type"), {
      target: { value: "user" },
    });

    expect(fixtures.requestedKeys).toContain(JSON.stringify(["members", "ws-triage"]));
    expect(optionLabels(selectUnder("feedback_triage.triager"))).toEqual(["—", "Rita"]);
  });

  it("saves the destination-scoped routing against the source workspace", () => {
    render(<FeedbackTriageTab />);

    fireEvent.click(screen.getByRole("button", { name: "feedback_triage.save" }));

    expect(fixtures.updates).toHaveLength(1);
    const [update] = fixtures.updates;
    expect(update?.workspaceId).toBe("ws-1");
    expect(update?.body).toMatchObject({
      default_project_id: "proj-triage",
      target_workspace_id: "ws-triage",
      triager_id: "agent-triage",
    });
  });

  it("disables the form and hides save when the viewer cannot edit", () => {
    fixtures.settings = { feedback_triage: {}, editable: false };
    render(<FeedbackTriageTab />);

    for (const select of screen.getAllByRole("combobox")) {
      expect(select).toHaveProperty("disabled", true);
    }
    expect(screen.queryByRole("button", { name: "feedback_triage.save" })).toBeNull();
  });
});
