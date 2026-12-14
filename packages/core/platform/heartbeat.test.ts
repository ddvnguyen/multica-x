// @vitest-environment jsdom
import { renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// Mock the workspace-storage module before importing the hook.
const mockGetCurrentWsId = vi.fn((): string | null => null);
const mockSubscribeToCurrentSlug = vi.fn((_fn: (slug: string | null) => void) => () => {});

vi.mock("./workspace-storage", () => ({
  getCurrentWsId: () => mockGetCurrentWsId(),
  subscribeToCurrentSlug: (fn: (slug: string | null) => void) => mockSubscribeToCurrentSlug(fn),
}));

// Mock the API client.
const mockRequest = vi.fn((_path: string, _body: object): Promise<void> => Promise.resolve());
vi.mock("../api", () => ({
  getApi: () => ({ request: (...args: [string, object]) => mockRequest(...args) }),
}));

import { useHeartbeat } from "./heartbeat";

/** Minimal authStore that mirrors the Zustand store shape. */
function makeAuthStore(user: { id?: string } | null = null) {
  const listeners = new Set<() => void>();
  const state = { user };
  return {
    getState: () => state,
    subscribe: (fn: () => void) => {
      listeners.add(fn);
      return () => { listeners.delete(fn); };
    },
    /** Test helper: mutate the user and fire subscribers. */
    setUser(u: { id?: string } | null) {
      state.user = u;
      listeners.forEach((fn) => fn());
    },
  };
}

describe("useHeartbeat", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    mockGetCurrentWsId.mockReturnValue(null);
    mockSubscribeToCurrentSlug.mockImplementation(() => () => {});
    mockRequest.mockClear();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("does not fire a heartbeat when no surface is provided", () => {
    const store = makeAuthStore({ id: "u1" });
    renderHook(() => useHeartbeat(undefined, store, "http://x"));
    expect(mockRequest).not.toHaveBeenCalled();
  });

  it("does not fire immediately when not authenticated", () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    const store = makeAuthStore(null);
    renderHook(() => useHeartbeat("web", store, "http://x"));
    expect(mockRequest).not.toHaveBeenCalled();
  });

  it("does not fire immediately when no workspace is set", () => {
    mockGetCurrentWsId.mockReturnValue(null);
    const store = makeAuthStore({ id: "u1" });
    renderHook(() => useHeartbeat("web", store, "http://x"));
    expect(mockRequest).not.toHaveBeenCalled();
  });

  it("fires the first beat when already authenticated and in a workspace on mount", () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    const store = makeAuthStore({ id: "u1" });
    renderHook(() => useHeartbeat("web", store, "http://x"));
    expect(mockRequest).toHaveBeenCalledTimes(1);
    const call = mockRequest.mock.calls[0]!;
    expect(call[0]).toContain("/api/workspaces/ws-1/moct/team/v1/presence/heartbeat");
  });

  it("fires the first beat when auth becomes available after mount", () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    const store = makeAuthStore(null);
    renderHook(() => useHeartbeat("web", store, "http://x"));
    expect(mockRequest).not.toHaveBeenCalled();

    // Simulate authentication event.
    store.setUser({ id: "u1" });
    expect(mockRequest).toHaveBeenCalledTimes(1);
  });

  it("fires the first beat when workspace becomes available after mount", () => {
    mockGetCurrentWsId.mockReturnValue(null);
    const store = makeAuthStore({ id: "u1" });

    type SlugListener = ((slug: string | null) => void) | null;
    let slugListener: SlugListener = null;
    mockSubscribeToCurrentSlug.mockImplementation((fn) => {
      slugListener = fn;
      return () => { slugListener = null; };
    });

    renderHook(() => useHeartbeat("web", store, "http://x"));
    expect(mockRequest).not.toHaveBeenCalled();

    // Simulate workspace slug becoming available.
    mockGetCurrentWsId.mockReturnValue("ws-1");
    (slugListener as SlugListener)?.("ws-1");
    expect(mockRequest).toHaveBeenCalledTimes(1);
  });

  it("does not fire a second beat on repeated auth events", () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    const store = makeAuthStore(null);
    renderHook(() => useHeartbeat("web", store, "http://x"));

    store.setUser({ id: "u1" });
    expect(mockRequest).toHaveBeenCalledTimes(1);

    // Another auth event should not fire a second immediate beat.
    store.setUser({ id: "u1" });
    // The interval is already running, so no extra immediate call.
    expect(mockRequest).toHaveBeenCalledTimes(1);
  });

  it("stays silent for a caller that is not the workspace Owner", () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    const store = makeAuthStore({ id: "u1" });
    renderHook(() => useHeartbeat("web", store, "http://x", false));
    expect(mockRequest).not.toHaveBeenCalled();

    // A later auth event must not start the loop either.
    store.setUser({ id: "u1" });
    expect(mockRequest).not.toHaveBeenCalled();
  });

  it("clears the interval on unmount", () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    const store = makeAuthStore({ id: "u1" });
    const clearIntervalSpy = vi.spyOn(global, "clearInterval");
    const { unmount } = renderHook(() => useHeartbeat("web", store, "http://x"));
    unmount();
    expect(clearIntervalSpy).toHaveBeenCalled();
    clearIntervalSpy.mockRestore();
  });
});