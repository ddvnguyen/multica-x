import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { IssueProperty, Workspace } from "@multica/core/types";

const mockState = vi.hoisted(() => ({
  role: "member" as "member" | "owner",
  settings: {} as Record<string, unknown>,
  properties: [] as IssueProperty[],
  updateWorkspace: vi.fn(),
  setQueryData: vi.fn(),
}));

import { renderWithI18n } from "../../test/i18n";
import { PropertiesTab } from "./properties-tab";

const OPTION_NAMES = ["Web", "Desktop", "Daemon", "CLI", "Mobile", "Server", "Billing", "Docs"];

const component: IssueProperty = {
  id: "prop-1",
  workspace_id: "workspace-1",
  name: "Component",
  type: "multi_select",
  description: "",
  icon: "",
  config: {
    options: OPTION_NAMES.map((name, i) => ({ id: `opt-${i}`, name, color: "#3b82f6" })),
  },
  archived: false,
  usage_count: 0,
  created_at: "2026-11-15T00:00:00Z",
  updated_at: "2026-11-15T00:00:00Z",
} as IssueProperty;

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "workspace-1",
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "workspace-1", name: "Acme", settings: mockState.settings }),
}));

vi.mock("@multica/core/api", () => ({
  api: { updateWorkspace: (...args: unknown[]) => mockState.updateWorkspace(...args) },
}));

vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (s: { user: { id: string } }) => unknown) =>
    select({ user: { id: "user-1" } }),
}));

vi.mock("@multica/core/workspace/queries", () => ({
  memberListOptions: (wsId: string) => ({ queryKey: ["members", wsId] }),
  workspaceKeys: { list: () => ["workspaces", "list"] },
}));

vi.mock("@multica/core/properties", () => ({
  propertyUsageListOptions: (wsId: string) => ({ queryKey: ["properties", wsId, "with-usage"] }),
  useCreateProperty: () => ({ mutate: vi.fn(), isPending: false }),
  useUpdateProperty: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@tanstack/react-query", () => ({
  queryOptions: <T,>(options: T) => options,
  useQueryClient: () => ({ setQueryData: (...args: unknown[]) => mockState.setQueryData(...args) }),
  useQuery: (options: { queryKey: unknown[] }) => {
    if (options.queryKey[0] === "members") {
      return {
        data: [{ user_id: "user-1", role: mockState.role, name: "Ada" }],
        isLoading: false,
      };
    }
    return { data: mockState.properties, isLoading: false };
  },
}));

describe("PropertiesTab options", () => {
  beforeEach(() => {
    mockState.role = "member";
    mockState.settings = {};
    mockState.properties = [component];
    mockState.updateWorkspace.mockReset();
    mockState.setQueryData.mockReset();
  });
  afterEach(() => cleanup());

  // The row shows only a few chips; the rest must stay reachable for members,
  // who have no edit menu to open the property.
  it("lets a member open every option from the keyboard", async () => {
    const user = userEvent.setup();
    renderWithI18n(<PropertiesTab />);

    expect(screen.queryByRole("button", { name: "Actions for Component" })).toBeNull();

    const trigger = screen.getByRole("button", { name: "Show all options for Component" });
    trigger.focus();
    await user.keyboard("{Enter}");

    const popup = await screen.findByRole("dialog");
    for (const name of OPTION_NAMES) {
      expect(within(popup).getByText(name)).toBeInTheDocument();
    }
  });

  describe("new-issue form configuration", () => {
    const second: IssueProperty = {
      ...component,
      id: "prop-2",
      name: "Severity",
      type: "select",
      config: { options: [{ id: "sev-1", name: "High", color: "#ef4444" }] },
    };

    beforeEach(() => {
      mockState.role = "owner";
      mockState.properties = [component, second];
      mockState.updateWorkspace.mockImplementation(async (_id: string, data: { settings?: Record<string, unknown> }) => ({
        id: "workspace-1",
        name: "Acme",
        settings: data.settings ?? {},
      }) as unknown as Workspace);
    });

    const switchByLabel = (label: string) => {
      const el = document.querySelector<HTMLElement>(`[role="switch"][aria-label="${label}"]`);
      if (!el) throw new Error(`switch not found: ${label}`);
      return el;
    };

    it("lists active properties with show/required toggles and saves the ordered form on change", async () => {
      const user = userEvent.setup();
      renderWithI18n(<PropertiesTab />);

      expect(screen.getByText("New-issue form")).toBeInTheDocument();
      const showSeverity = switchByLabel("Show Severity on the new-issue form");
      const requireSeverity = switchByLabel("Require Severity on the new-issue form");

      await user.click(requireSeverity);
      expect(mockState.updateWorkspace).toHaveBeenLastCalledWith("workspace-1", {
        settings: {
          issue_create_form: [
            { property_id: "prop-1", required: false },
            { property_id: "prop-2", required: true },
          ],
        },
      });

      await user.click(showSeverity);
      expect(mockState.updateWorkspace).toHaveBeenLastCalledWith("workspace-1", {
        settings: {
          issue_create_form: [{ property_id: "prop-1", required: false }],
        },
      });
    });

    it("reorders shown properties and reflects the stored order and required flags", async () => {
      mockState.settings = {
        issue_create_form: [
          { property_id: "prop-2", required: true },
          { property_id: "prop-1", required: false },
        ],
      };
      const user = userEvent.setup();
      renderWithI18n(<PropertiesTab />);

      const rows = document.querySelectorAll("[data-create-form-row]");
      expect(Array.from(rows).map((row) => row.getAttribute("data-create-form-row"))).toEqual(["prop-2", "prop-1"]);
      expect(switchByLabel("Require Severity on the new-issue form")).toHaveAttribute("aria-checked", "true");

      await user.click(screen.getByRole("button", { name: "Move Severity down" }));
      expect(mockState.updateWorkspace).toHaveBeenLastCalledWith("workspace-1", {
        settings: {
          issue_create_form: [
            { property_id: "prop-1", required: false },
            { property_id: "prop-2", required: true },
          ],
        },
      });
    });

    it("shows no edit controls to members", () => {
      mockState.role = "member";
      renderWithI18n(<PropertiesTab />);
      expect(screen.getByText("New-issue form")).toBeInTheDocument();
      expect(document.querySelector('[role="switch"][aria-label*="on the new-issue form"]')).toBeNull();
    });
  });
});
