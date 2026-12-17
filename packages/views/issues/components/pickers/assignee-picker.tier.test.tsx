import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@multica/core/i18n/react";
import enIssues from "../../../locales/en/issues.json";
import enMoct from "../../../locales/en/moct.json";
import { AssigneePicker } from "./assignee-picker";

const AGENTS = [
  { id: "agent-1", name: "Helper", archived_at: null, visibility: "workspace", tier_ids: [] },
  {
    id: "role-1",
    name: "Picky",
    archived_at: null,
    visibility: "workspace",
    subtype: "role",
    tier_role: "engineer",
    tier_ids: ["tier-a"],
  },
];

const TIERS = [
  { id: "tier-a", name: "fast", enabled: true, model: "model-a", provider: "codebuddy" },
  { id: "tier-b", name: "slow", enabled: false, model: "model-b", provider: "freebuff" },
];

vi.mock("@tanstack/react-query", () => ({
  useQuery: ({ queryKey }: { queryKey: string[] }) => {
    if (queryKey[0] === "members") return { data: [] };
    if (queryKey[0] === "agents") return { data: AGENTS };
    if (queryKey[0] === "workspaces" || (queryKey as string[]).includes("tiers")) {
      return { data: TIERS };
    }
    return { data: [] };
  },
  // M-493: one member query per eligible tier. The fixtures have no members,
  // so the tree falls back to each tier's legacy provider/model columns.
  useQueries: ({ queries }: { queries: unknown[] }) => queries.map(() => ({ data: [] })),
}));

vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "workspace-1" }));
vi.mock("@multica/core/auth", () => ({ useAuthStore: () => ({ id: "user-1" }) }));
vi.mock("@multica/core/agents", () => ({ isAgentRuntimeBound: () => true, isAgentRunnable: () => true, isRoleAgent: (a: { subtype?: string }) => a?.subtype === "role", useAgentRoleTypeEnabled: () => true }));
vi.mock("@multica/core/permissions", () => ({
  canAssignAgentToIssue: () => ({ allowed: true }),
}));
vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({ getActorName: () => "Unassigned" }),
}));
vi.mock("@multica/core/workspace/queries", () => ({
  memberListOptions: () => ({ queryKey: ["members"] }),
  agentListOptions: () => ({ queryKey: ["agents"] }),
  squadListOptions: () => ({ queryKey: ["squads"] }),
  assigneeFrequencyOptions: () => ({ queryKey: ["frequency"] }),
  modelTiersOptions: () => ({ queryKey: ["workspaces", "ws", "tiers"] }),
  modelTierMembersOptions: (_ws: string, tierId: string) => ({
    queryKey: ["workspaces", "ws", "tiers", tierId, "members"],
  }),
}));
vi.mock("@multica/core/runtimes/queries", () => ({
  runtimeListOptions: () => ({ queryKey: ["runtimes"] }),
}));
vi.mock("../../../common/actor-avatar", () => ({
  ActorAvatar: () => <span data-testid="actor-avatar" />,
}));

// M-633: `tierPick` is Role-only. Picking a plain Agent confirms
// immediately with no tier step and no `tier_id`; picking a Role advances
// to the model → runtime tier step (Auto default) and confirms role+tier in
// one update. Disabled tiers are hidden and the list is scoped to the Role's
// tier_role table.
describe("AssigneePicker tier step", () => {
  function renderTierPicker(onUpdate: (u: unknown) => void) {
    return render(
      <I18nProvider locale="en" resources={{ en: { issues: enIssues, moct: enMoct } }}>
        <AssigneePicker
          assigneeType={null}
          assigneeId={null}
          onUpdate={onUpdate}
          open
          onOpenChange={() => {}}
          tierPick
        />
      </I18nProvider>,
    );
  }

  async function openTierStep(user: ReturnType<typeof userEvent.setup>, role = "Picky") {
    await user.click(await screen.findByText(role));
  }

  it("confirms a plain Agent immediately with no tier step", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn();
    renderTierPicker(onUpdate);

    await user.click(await screen.findByText("Helper"));

    expect(onUpdate).toHaveBeenCalledWith({
      assignee_type: "agent",
      assignee_id: "agent-1",
    });
    expect(screen.queryByText("Auto (resolver picks)")).toBeNull();
  });

  it("confirms role+Auto without a tier id", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn();
    renderTierPicker(onUpdate);

    await openTierStep(user);
    await user.click(await screen.findByText("Auto (resolver picks)"));

    expect(onUpdate).toHaveBeenCalledWith({
      assignee_type: "agent",
      assignee_id: "role-1",
    });
  });

  // M-957: the tier picker is a flat Role tier list. Line 1 names the tier,
  // Line 2 names the model that will run, and picking the row writes the tier.
  it("picks a tier row directly and writes the tier id", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn();
    renderTierPicker(onUpdate);

    await openTierStep(user);
    expect(await screen.findByText("#fast")).toBeTruthy();
    expect(await screen.findByText("model-a")).toBeTruthy();
    expect(screen.queryByText("Runtime")).toBeNull();
    await user.click(screen.getByText("#fast"));

    expect(onUpdate).toHaveBeenCalledWith({
      assignee_type: "agent",
      assignee_id: "role-1",
      tier_id: "tier-a",
    });
    expect(screen.queryByText(/#slow/)).toBeNull();
  });

  it("shows only the tiers the role supports", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn();
    renderTierPicker(onUpdate);

    await openTierStep(user, "Picky");
    expect(await screen.findByText("#fast")).toBeTruthy();
    expect(await screen.findByText("model-a")).toBeTruthy();
    expect(screen.queryByText("#slow")).toBeNull();
  });

  it("unassigned picks bypass the tier step", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn();
    render(
      <I18nProvider locale="en" resources={{ en: { issues: enIssues, moct: enMoct } }}>
        <AssigneePicker
          assigneeType={null}
          assigneeId={null}
          onUpdate={onUpdate}
          open
          onOpenChange={() => {}}
          tierPick
        />
      </I18nProvider>,
    );

    const unassigned = await screen.findAllByText("Unassigned");
    const row = unassigned[unassigned.length - 1];
    if (!row) throw new Error("unassigned row missing");
    await user.click(row);

    expect(onUpdate).toHaveBeenCalledWith({ assignee_type: null, assignee_id: null });
  });
});

// M-957: the selected Role's tier tag renders INSIDE the assignee trigger next
// to the Agent name — not as a separate row below the toolbar.
describe("AssigneePicker inline tier tag", () => {
  function renderTrigger(assigneeId: string, tierId: string | null | undefined, tierName?: string) {
    return render(
      <I18nProvider locale="en" resources={{ en: { issues: enIssues, moct: enMoct } }}>
        <AssigneePicker
          assigneeType="agent"
          assigneeId={assigneeId}
          onUpdate={vi.fn()}
          tierId={tierId}
          {...(tierName !== undefined ? { tierName } : {})}
        />
      </I18nProvider>,
    );
  }

  it("shows #auto inside the pill for a Role on Auto", () => {
    renderTrigger("role-1", null);
    expect(screen.getByTestId("assignee-tier-tag")).toHaveTextContent("#auto");
  });

  it("resolves a pinned tier id to its #name inside the pill", () => {
    renderTrigger("role-1", "tier-a");
    expect(screen.getByTestId("assignee-tier-tag")).toHaveTextContent("#fast");
  });

  it("prefers an explicit tierName (e.g. from issue.latest_run)", () => {
    renderTrigger("role-1", "tier-gone", "gemini-neon");
    expect(screen.getByTestId("assignee-tier-tag")).toHaveTextContent("#gemini-neon");
  });

  it("renders no tier tag for a plain Agent or when no tier prop is passed", () => {
    const { unmount } = renderTrigger("agent-1", "tier-a");
    expect(screen.queryByTestId("assignee-tier-tag")).toBeNull();
    unmount();
    renderTrigger("role-1", undefined);
    expect(screen.queryByTestId("assignee-tier-tag")).toBeNull();
  });
});
