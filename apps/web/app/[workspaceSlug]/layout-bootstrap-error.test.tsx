import { Suspense, type ReactNode } from "react";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  user: {
    id: "user-1",
    onboarded_at: "2026-01-01T00:00:00Z",
  } as { id: string; onboarded_at: string | null } | null,
  isAuthLoading: false,
  workspace: null as { id: string; slug: string } | null,
  workspaceError: false,
  workspacePromise: null as Promise<{ id: string; slug: string } | null> | null,
  hasBeenSeen: false,
  pathname: "/acme/issues",
  replace: vi.fn(),
  logout: vi.fn(),
}));

vi.mock("next/navigation", () => ({
  useRouter: () => ({ replace: state.replace }),
  usePathname: () => state.pathname,
}));

vi.mock("@multica/core/auth", () => ({
  useAuthStore: (
    selector: (auth: {
      user: typeof state.user;
      isLoading: boolean;
    }) => unknown,
  ) => selector({ user: state.user, isLoading: state.isAuthLoading }),
}));

vi.mock("@multica/core/workspace", () => ({
  workspaceBySlugOptions: (slug: string) => ({
    queryKey: ["workspace-by-slug", slug],
    queryFn: async () => {
      if (state.workspacePromise) return state.workspacePromise;
      if (state.workspaceError) throw new Error("temporary failure");
      return state.workspace;
    },
  }),
}));

vi.mock("@multica/core/paths", async () => {
  const actual = await vi.importActual<typeof import("@multica/core/paths")>(
    "@multica/core/paths",
  );
  return {
    ...actual,
    paths: {
      login: () => "/login",
      onboarding: () => "/onboarding",
    },
  };
});

vi.mock("@multica/core/platform", () => ({
  setCurrentWorkspace: vi.fn(),
}));

vi.mock("@multica/views/workspace/no-access-page", () => ({
  NoAccessPage: () => <div data-testid="no-access" />,
}));

vi.mock("@multica/views/workspace/use-workspace-seen", () => ({
  useWorkspaceSeen: () => state.hasBeenSeen,
}));

vi.mock("@multica/views/layout", () => ({
  AppShellSkeleton: () => <div data-testid="workspace-loading" />,
}));

vi.mock("@/components/workspace-bootstrap-error", () => ({
  WorkspaceBootstrapError: ({
    onRetry,
    isRetrying,
  }: {
    onRetry: () => void;
    isRetrying?: boolean;
  }) => (
    <div data-testid="workspace-bootstrap-error">
      <button type="button" onClick={onRetry} disabled={isRetrying}>
        {isRetrying ? "Retrying..." : "Retry"}
      </button>
      <button type="button" onClick={state.logout}>
        Sign out
      </button>
    </div>
  ),
}));

import WorkspaceLayout from "./layout";

function makeParams(workspaceSlug: string) {
  return Object.assign(Promise.resolve({ workspaceSlug }), {
    status: "fulfilled",
    value: { workspaceSlug },
  });
}

function renderLayout(slug = "acme") {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  );
  const result = render(
    <Suspense fallback={<div data-testid="route-loading" />}>
      <WorkspaceLayout params={makeParams(slug)}>
        <div data-testid="workspace-content" />
      </WorkspaceLayout>
    </Suspense>,
    { wrapper },
  );
  return { ...result, queryClient };
}

beforeEach(() => {
  vi.clearAllMocks();
  state.user = {
    id: "user-1",
    onboarded_at: "2026-01-01T00:00:00Z",
  };
  state.isAuthLoading = false;
  state.workspace = null;
  state.workspaceError = false;
  state.workspacePromise = null;
  state.hasBeenSeen = false;
  state.pathname = "/acme/issues";
});

describe("WorkspaceLayout bootstrap error recovery", () => {
  it("keeps WorkspaceBootstrapError mounted with Retry disabled during refetch, then renders children on success", async () => {
    state.workspaceError = true;
    renderLayout();

    expect(
      await screen.findByTestId("workspace-bootstrap-error"),
    ).toBeInTheDocument();

    let resolveRetry!: (value: { id: string; slug: string }) => void;
    state.workspaceError = false;
    state.workspacePromise = new Promise((resolve) => {
      resolveRetry = resolve;
    });

    fireEvent.click(screen.getByRole("button", { name: /^retry$/i }));

    await waitFor(() => {
      expect(screen.getByTestId("workspace-bootstrap-error")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: /retrying/i })).toBeDisabled();
    });
    expect(screen.queryByTestId("workspace-loading")).toBeNull();

    await act(async () => {
      resolveRetry({ id: "ws-acme", slug: "acme" });
    });

    expect(await screen.findByTestId("workspace-content")).toBeInTheDocument();
    expect(screen.queryByTestId("workspace-bootstrap-error")).toBeNull();
  });

  it("keeps children mounted when a background refetch fails", async () => {
    state.workspace = { id: "ws-acme", slug: "acme" };
    const { queryClient } = renderLayout("acme");

    expect(await screen.findByTestId("workspace-content")).toBeInTheDocument();

    state.workspaceError = true;
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["workspace-by-slug", "acme"] });
    });

    expect(screen.getByTestId("workspace-content")).toBeInTheDocument();
    expect(screen.queryByTestId("workspace-bootstrap-error")).toBeNull();
  });

  it("calls logout when Sign out is clicked on WorkspaceBootstrapError", async () => {
    state.workspaceError = true;
    renderLayout();

    expect(
      await screen.findByTestId("workspace-bootstrap-error"),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /sign out/i }));
    expect(state.logout).toHaveBeenCalledTimes(1);
  });
});
