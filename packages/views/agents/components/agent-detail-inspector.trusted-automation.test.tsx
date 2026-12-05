// @vitest-environment jsdom

import { afterEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, screen } from "@testing-library/react";
import type { Agent, MemberWithUser } from "@multica/core/types";
import { renderWithI18n } from "../../test/i18n";

vi.mock("@multica/core/api", () => ({ api: {} }));
vi.mock("../../common/avatar-upload-control", () => ({ AvatarUploadControl: () => null }));
vi.mock("./inspector/runtime-picker", () => ({ RuntimePicker: () => null }));
vi.mock("./inspector/agent-preset-editor", () => ({ AgentPresetEditor: () => null }));

import { AgentDetailInspector } from "./agent-detail-inspector";

const ADMIN = "Administer the workspace";
const CROSS = "Act in other workspaces";

function renderInspector(role: string, flags: Record<string, unknown> = {}) {
  const onUpdate = vi.fn(async () => {});
  renderWithI18n(
    <QueryClientProvider client={new QueryClient()}>
      <AgentDetailInspector
        agent={{ id: "agent-1", workspace_id: "workspace-1", name: "Lambda", description: "", ...flags } as Agent}
        runtime={null}
        runtimes={[]}
        members={[{ user_id: "user-1", role } as MemberWithUser]}
        currentUserId="user-1"
        canEdit
        onUpdate={onUpdate}
      />
    </QueryClientProvider>,
  );
  return onUpdate;
}

describe("AgentDetailInspector trusted automation", () => {
  afterEach(cleanup);

  it("lets the workspace owner turn an opt-in on and off", () => {
    const onUpdate = renderInspector("owner", { allow_cross_workspace: true });
    const admin = screen.getByRole("switch", { name: ADMIN });
    const cross = screen.getByRole("switch", { name: CROSS });
    expect(admin.getAttribute("aria-checked")).toBe("false");
    expect(cross.getAttribute("aria-checked")).toBe("true");
    fireEvent.click(admin);
    expect(onUpdate).toHaveBeenCalledWith("agent-1", { allow_human_triggered_admin: true });
    fireEvent.click(cross);
    expect(onUpdate).toHaveBeenCalledWith("agent-1", { allow_cross_workspace: false });
  });

  it("reads anything but true as off", () => {
    renderInspector("owner", { allow_human_triggered_admin: "false", allow_cross_workspace: null });
    for (const name of [ADMIN, CROSS]) {
      expect(screen.getByRole("switch", { name }).getAttribute("aria-checked")).toBe("false");
    }
  });

  it.each(["admin", "member"])("hides the opt-ins from a workspace %s", (role) => {
    renderInspector(role);
    expect(screen.queryByRole("switch", { name: ADMIN })).toBeNull();
    expect(screen.queryByRole("switch", { name: CROSS })).toBeNull();
  });
});
