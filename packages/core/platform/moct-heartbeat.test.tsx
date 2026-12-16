// @vitest-environment jsdom
import { render } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const mockUseHeartbeat = vi.fn<(surface: string | undefined, store: unknown, url: string, enabled?: boolean) => void>();
vi.mock("./heartbeat", () => ({
  useHeartbeat: (surface: string | undefined, store: unknown, url: string, enabled?: boolean) =>
    mockUseHeartbeat(surface, store, url, enabled),
}));

const mockUseQuery = vi.fn<(options: unknown) => { data: { user_id: string; role: string }[] | undefined }>(() => ({ data: undefined }));
vi.mock("@tanstack/react-query", () => ({
  useQuery: (options: unknown) => mockUseQuery(options),
}));

vi.mock("../auth", () => ({
  useAuthStore: (selector: (state: { user: { id: string } }) => unknown) => selector({ user: { id: "u1" } }),
}));

vi.mock("../workspace/queries", () => ({
  memberListOptions: (wsId: string) => ({ queryKey: ["members", wsId] }),
}));

vi.mock("./workspace-storage", () => ({
  getCurrentWsId: () => "ws-1",
  subscribeToCurrentSlug: () => () => {},
}));

import { MoctHeartbeat } from "./moct-heartbeat";

const authStore = { getState: () => ({ user: { id: "u1" } }), subscribe: () => () => {} };

describe("MoctHeartbeat", () => {
  beforeEach(() => {
    mockUseHeartbeat.mockClear();
    mockUseQuery.mockReturnValue({ data: undefined });
  });

  it("stays disabled until the member list resolves", () => {
    render(<MoctHeartbeat surface="web" authStore={authStore} apiBaseUrl="http://x" />);
    expect(mockUseHeartbeat).toHaveBeenLastCalledWith("web", authStore, "http://x", false);
  });

  it("enables the heartbeat for the workspace Owner", () => {
    mockUseQuery.mockReturnValue({ data: [{ user_id: "u1", role: "owner" }] });
    render(<MoctHeartbeat surface="dsh-plugin" authStore={authStore} apiBaseUrl="http://x" />);
    expect(mockUseHeartbeat).toHaveBeenLastCalledWith("dsh-plugin", authStore, "http://x", true);
  });

  it("keeps the heartbeat off for a guest, whose writes the server refuses", () => {
    mockUseQuery.mockReturnValue({ data: [{ user_id: "u1", role: "guest" }] });
    render(<MoctHeartbeat surface="web" authStore={authStore} apiBaseUrl="http://x" />);
    expect(mockUseHeartbeat).toHaveBeenLastCalledWith("web", authStore, "http://x", false);
  });

  it("keeps the heartbeat off for a plain member", () => {
    mockUseQuery.mockReturnValue({ data: [{ user_id: "u1", role: "member" }] });
    render(<MoctHeartbeat surface="web" authStore={authStore} apiBaseUrl="http://x" />);
    expect(mockUseHeartbeat).toHaveBeenLastCalledWith("web", authStore, "http://x", false);
  });
});
