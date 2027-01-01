import React from "react";
import { describe, expect, it, vi, beforeEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";

const requestMock = vi.fn();

vi.mock("@multica/core/api", () => ({
  api: { request: (...args: unknown[]) => requestMock(...args) },
  clientErrorMessage: (err: unknown) => (err instanceof Error ? err.message : undefined),
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "ws-1", name: "MMX", slug: "mmx" }),
  useWorkspacePaths: () => ({
    issueDetail: (id: string) => `/mmx/issues/${id}`,
  }),
}));

vi.mock("../../navigation", () => ({
  AppLink: ({ href, children, ...rest }: React.AnchorHTMLAttributes<HTMLAnchorElement> & { href: string }) => (
    <a href={href} {...rest}>{children}</a>
  ),
}));

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

import { FeaturesReleasesTab } from "./features-releases-tab";

const baseFlags = {
  can_edit: true,
  flags: [
    {
      key: "mmx_threads",
      name: "Threads",
      description: "Issue-backed coordination threads.",
      env_var: "FF_MMX_THREADS",
      default_enabled: true,
      frontend_public: true,
      env_kill_switch: false,
      db_override: null,
      effective_enabled: true,
      source: "default",
    },
    {
      key: "mmx_run_scoring",
      name: "Run Scoring & Telemetry",
      description: "Per-run task intake telemetry.",
      env_var: "FF_MMX_RUN_SCORING",
      default_enabled: true,
      frontend_public: false,
      env_kill_switch: true,
      db_override: null,
      effective_enabled: false,
      source: "env_kill_switch",
    },
  ],
};

const baseStatus = {
  current_env: "dsh-z",
  version: "v0.17.4-abc123456",
  commit: "abc123456789",
  started_at: "2027-01-01T08:00:00Z",
  targets: [
    {
      label: "dsh-x (prod)",
      configured: true,
      reachable: true,
      version: "v0.17.4-prod12345",
      commit: "prod12345678",
    },
  ],
};

const baseQueue = {
  items: [
    {
      id: "issue-1",
      identifier: "M-1312",
      title: "Owner UI: Features & Releases",
      priority: "high",
      updated_at: "2027-01-01T09:00:00Z",
      release_note: "Release: promote dsh-z -> dsh-x after verification",
    },
  ],
};

describe("FeaturesReleasesTab", () => {
  beforeEach(() => {
    requestMock.mockReset();
  });

  it("renders release status, flags, and release queue and toggles a flag", async () => {
    requestMock.mockImplementation((url: string, opts?: { method?: string; body?: string }) => {
      if (url.endsWith("/mmx/feature-flags") && !opts?.method) return Promise.resolve(baseFlags);
      if (url.endsWith("/mmx/releases/status")) return Promise.resolve(baseStatus);
      if (url.endsWith("/mmx/releases/queue")) return Promise.resolve(baseQueue);
      if (url.endsWith("/mmx/feature-flags/mmx_threads") && opts?.method === "PUT") {
        return Promise.resolve({
          ...baseFlags.flags[0],
          db_override: false,
          effective_enabled: false,
          source: "db_override",
        });
      }
      return Promise.reject(new Error(`unexpected request: ${url}`));
    });

    render(<FeaturesReleasesTab />);

    await waitFor(() => {
      expect(screen.getByText("Features & Releases")).toBeTruthy();
    });

    expect(screen.getByText("v0.17.4-abc123456")).toBeTruthy();
    expect(screen.getByText("v0.17.4-prod12345")).toBeTruthy();
    expect(screen.getByText("Env Kill-Switch")).toBeTruthy();
    expect(screen.getByText("M-1312")).toBeTruthy();

    // Env kill-switched flag switch is disabled.
    const killedSwitch = screen.getByRole("switch", { name: "Toggle Run Scoring & Telemetry" });
    expect(killedSwitch.getAttribute("aria-disabled")).toBe("true");

    // Owner toggles Threads OFF in 1 click.
    const threadsSwitch = screen.getByRole("switch", { name: "Toggle Threads" });
    fireEvent.click(threadsSwitch);

    await waitFor(() => {
      expect(requestMock).toHaveBeenCalledWith(
        "/api/workspaces/ws-1/mmx/feature-flags/mmx_threads",
        { method: "PUT", body: JSON.stringify({ enabled: false }) },
      );
    });

    await waitFor(() => {
      expect(screen.getByText("DB Override")).toBeTruthy();
    });
  });

  it("disables all toggles when caller is read-only", async () => {
    requestMock.mockImplementation((url: string) => {
      if (url.endsWith("/mmx/feature-flags")) return Promise.resolve({ ...baseFlags, can_edit: false });
      if (url.endsWith("/mmx/releases/status")) return Promise.resolve(baseStatus);
      if (url.endsWith("/mmx/releases/queue")) return Promise.resolve({ items: [] });
      return Promise.reject(new Error(`unexpected request: ${url}`));
    });

    render(<FeaturesReleasesTab />);

    await waitFor(() => {
      expect(screen.getByText(/only a workspace owner can toggle flags/i)).toBeTruthy();
    });
    const threadsSwitch = screen.getByRole("switch", { name: "Toggle Threads" });
    expect(threadsSwitch.getAttribute("aria-disabled")).toBe("true");
  });
});
