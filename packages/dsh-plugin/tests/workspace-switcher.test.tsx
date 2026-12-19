import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

vi.mock("@multica/core/workspace/avatar-url", () => ({
  resolvePublicFileUrl: (url: string | null | undefined) => url ?? null,
  resolvePublicFileUrlWithBase: (url: string | null | undefined) => url ?? null,
}));
import { WorkspaceSwitcher } from "../src/client/workspace-switcher";

const DEMO = {
  id: "ws-1",
  slug: "demo",
  name: "Demo",
  description: null,
  context: null,
  settings: {},
  repos: [],
  issue_prefix: "MUL",
  avatar_url: null,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
};
const OTHER = { ...DEMO, id: "ws-2", slug: "other", name: "Other" };

describe("WorkspaceSwitcher (M-1035)", () => {
  it("shows the active workspace and offers the other readable workspaces", async () => {
    const onSelect = vi.fn();
    render(
      <WorkspaceSwitcher
        workspaces={[DEMO, OTHER]}
        workspace={DEMO}
        onSelect={onSelect}
      />,
    );
    const trigger = screen.getByLabelText("Workspace");
    expect(trigger).toHaveTextContent("Demo");

    fireEvent.click(trigger);
    const other = screen.getByRole("option", { name: /Other/ });
    expect(other).toBeInTheDocument();
    fireEvent.mouseMove(other);
    await waitFor(() => expect(other).toHaveAttribute("data-highlighted"));
    fireEvent.click(other);
    expect(onSelect).toHaveBeenCalledWith("other");
  });
});
