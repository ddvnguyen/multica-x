// @vitest-environment jsdom

import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../../locales/en/common.json";
import enMoct from "../../locales/en/moct.json";
import enSettings from "../../locales/en/settings.json";
import { ApiError } from "@multica/core/api";

const h = vi.hoisted(() => ({
  flag: true,
  role: "owner" as string,
  workspace: { id: "ws-1", name: "Target" } as any,
  request: vi.fn(),
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => h.workspace,
}));
vi.mock("@multica/core/permissions", () => ({
  useCurrentMember: () => ({ userId: "user-1", role: h.role, member: null, isLoading: false }),
}));
vi.mock("@multica/core/config", () => ({
  useFeatureEnabled: () => h.flag,
}));
const listWorkspaces = vi.hoisted(() => vi.fn().mockResolvedValue([]));
vi.mock("@multica/core/api", async (orig) => ({
  ...(await orig<typeof import("@multica/core/api")>()),
  api: { request: h.request, listWorkspaces },
}));

import { InheritanceTab } from "./inheritance-tab";

const TEST_RESOURCES = { en: { common: enCommon, settings: enSettings, moct: enMoct } };

function renderTab() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <I18nProvider locale="en" resources={TEST_RESOURCES}>
        <InheritanceTab />
      </I18nProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  h.flag = true;
  h.role = "owner";
  h.request.mockReset();
  listWorkspaces.mockReset();
  listWorkspaces.mockResolvedValue([]);
});

describe("InheritanceTab", () => {
  it("renders nothing when feature flag is off", () => {
    h.flag = false;
    const { container } = renderTab();
    expect(container.textContent).toBe("");
  });

  it("shows not-linked state when no link", async () => {
    h.request.mockImplementation(async (path: string) => {
      if (path.includes("/config-link")) {
        throw new ApiError("not found", 404, "Not Found");
      }
      return [];
    });
    renderTab();
    await waitFor(() => {
      expect(screen.getByText(/Inherit agents and tiers/i)).toBeInTheDocument();
    });
  });

  it("previews skills and agents with actions, no runtime and needs setup", async () => {
    const user = userEvent.setup();
    listWorkspaces.mockResolvedValue([{ id: "ws-2", name: "Source Workspace" }]);
    h.request.mockImplementation(async (path: string) => {
      if (path.includes("/config-link/preview")) {
        return {
          roles: [],
          tiers: [],
          skills: [{ name: "locked-skill", action: "skip", adoptable: true }],
          agents: [
            { name: "orphan-agent", action: "no_runtime", adoptable: false, runtime_bound: false, needs_setup: true },
            { name: "same-agent", action: "skip", adoptable: true, runtime_bound: true, needs_setup: false },
          ],
        };
      }
      if (path.includes("/config-link")) {
        throw new ApiError("not found", 404, "Not Found");
      }
      return [];
    });
    renderTab();
    const trigger = await screen.findByRole("combobox");
    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "Source Workspace" }));
    const previewButton = screen.getByRole("button", { name: /Preview/i });
    await waitFor(() => expect(previewButton).toBeEnabled());
    await user.click(previewButton);
    await waitFor(() => {
      expect(screen.getByText(/locked-skill: skip/i)).toBeInTheDocument();
      expect(screen.getByText(/orphan-agent: no_runtime \(no runtime\) needs setup/i)).toBeInTheDocument();
      expect(screen.getByText(/same-agent: skip/i)).toBeInTheDocument();
    });
  });

  it("shows linked state with source name", async () => {
    listWorkspaces.mockResolvedValue([{ id: "ws-2", name: "Source Workspace" }]);
    h.request.mockImplementation(async (path: string) => {
      if (path.includes("/config-link")) {
        return { workspace_id: "ws-1", source_workspace_id: "ws-2" };
      }
      return [];
    });
    renderTab();
    await waitFor(() => {
      expect(screen.getByText(/Linked to source workspace Source Workspace/i)).toBeInTheDocument();
    });
  });
});
