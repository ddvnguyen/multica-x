import { describe, expect, it, vi, beforeEach } from "vitest";
import { renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";

const replace = vi.fn();
const request = vi.fn();
let guest = false;

vi.mock("@multica/core/api", () => ({ api: { request: (...args: unknown[]) => request(...args) } }));
vi.mock("@multica/core/config", () => ({ useFeatureEnabled: () => true }));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));
vi.mock("@multica/core/paths", () => ({ useWorkspacePaths: () => ({ threads: () => "/acme/threads" }) }));
vi.mock("@multica/core/permissions", () => ({ useIsGuest: () => guest }));
vi.mock("../navigation", () => ({ useNavigation: () => ({ replace }) }));

import { ThreadLinksProvider, useThreadRedirect } from "./thread-links";

function wrapper(hosted: boolean) {
  const client = new QueryClient();
  return function Wrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        {hosted ? <ThreadLinksProvider>{children}</ThreadLinksProvider> : children}
      </QueryClientProvider>
    );
  };
}

const thread = (issueId: string, projectId?: string) => ({
  id: `t-${issueId}`,
  workspace_id: "ws-1",
  issue_id: issueId,
  project_id: projectId,
});

describe("useThreadRedirect", () => {
  beforeEach(() => {
    guest = false;
    replace.mockReset();
    request.mockReset();
    request.mockResolvedValue({ threads: [thread("ws-issue"), thread("p-issue", "p-1")] });
  });

  it("sends a workspace thread notification to Threads on its comment", async () => {
    const { result } = renderHook(() => useThreadRedirect("ws-issue", "c-9"), { wrapper: wrapper(true) });
    await waitFor(() => expect(replace).toHaveBeenCalledWith("/acme/threads#comment-c-9"));
    expect(result.current).toBe(true);
  });

  it("keeps the project scope", async () => {
    renderHook(() => useThreadRedirect("p-issue"), { wrapper: wrapper(true) });
    await waitFor(() => expect(replace).toHaveBeenCalledWith("/acme/threads?project=p-1"));
  });

  it("leaves ordinary issues alone", async () => {
    const { result } = renderHook(() => useThreadRedirect("plain-issue"), { wrapper: wrapper(true) });
    await waitFor(() => expect(request).toHaveBeenCalled());
    expect(replace).not.toHaveBeenCalled();
    expect(result.current).toBe(false);
  });

  it("does nothing on a host without a Threads page", () => {
    renderHook(() => useThreadRedirect("ws-issue"), { wrapper: wrapper(false) });
    expect(request).not.toHaveBeenCalled();
    expect(replace).not.toHaveBeenCalled();
  });

  it("does not query threads for a guest", () => {
    guest = true;
    renderHook(() => useThreadRedirect("ws-issue"), { wrapper: wrapper(true) });
    expect(request).not.toHaveBeenCalled();
    expect(replace).not.toHaveBeenCalled();
  });
});
