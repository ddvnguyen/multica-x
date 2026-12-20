// @vitest-environment jsdom
import { act, renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement, type ReactNode } from "react";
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
import { ownerPresenceKeys } from "./owner-presence";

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
    mockRequest.mockReset();
    mockRequest.mockImplementation(() => Promise.resolve());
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

  it("beats immediately on tab focus, throttled to one per 5s", async () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    const store = makeAuthStore({ id: "u1" });
    renderHook(() => useHeartbeat("web", store, "http://x"));
    expect(mockRequest).toHaveBeenCalledTimes(1);

    // Focus right away is throttled away (the mount beat just fired).
    act(() => { window.dispatchEvent(new Event("focus")); });
    expect(mockRequest).toHaveBeenCalledTimes(1);

    await act(async () => { vi.advanceTimersByTime(6_000); });
    act(() => { window.dispatchEvent(new Event("focus")); });
    expect(mockRequest).toHaveBeenCalledTimes(2);

    // A burst of return events still collapses to the one beat.
    act(() => {
      window.dispatchEvent(new Event("focus"));
      window.dispatchEvent(new Event("pageshow"));
      window.dispatchEvent(new Event("online"));
    });
    expect(mockRequest).toHaveBeenCalledTimes(2);
  });

  it("beats on becoming visible and on pageshow/online, not when hidden", async () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    const store = makeAuthStore({ id: "u1" });
    renderHook(() => useHeartbeat("web", store, "http://x"));
    expect(mockRequest).toHaveBeenCalledTimes(1);

    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    await act(async () => { vi.advanceTimersByTime(6_000); });
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(mockRequest).toHaveBeenCalledTimes(1);

    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
    await act(async () => { vi.advanceTimersByTime(6_000); });
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(mockRequest).toHaveBeenCalledTimes(2);

    await act(async () => { vi.advanceTimersByTime(6_000); });
    act(() => { window.dispatchEvent(new Event("pageshow")); });
    expect(mockRequest).toHaveBeenCalledTimes(3);

    await act(async () => { vi.advanceTimersByTime(6_000); });
    act(() => { window.dispatchEvent(new Event("online")); });
    expect(mockRequest).toHaveBeenCalledTimes(4);
  });

  it("sends an abort signal and does not block later beats after a hung beat times out", async () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    mockRequest.mockImplementation(() => new Promise<never>(() => {}));
    const store = makeAuthStore({ id: "u1" });
    renderHook(() => useHeartbeat("web", store, "http://x"));
    expect(mockRequest).toHaveBeenCalledTimes(1);
    expect((mockRequest.mock.calls[0]![1] as { signal?: unknown }).signal).toBeInstanceOf(AbortSignal);

    await act(async () => { vi.advanceTimersByTime(10_000); });

    mockRequest.mockImplementation(() => Promise.resolve());
    act(() => { window.dispatchEvent(new Event("focus")); });
    expect(mockRequest).toHaveBeenCalledTimes(2);
  });

  it("seeds the owner-presence cache from the beat response so the dot updates immediately", async () => {
    mockGetCurrentWsId.mockReturnValue("ws-1");
    mockRequest.mockImplementation(async () => ({
      ok: true,
      state: "online",
      since: "2026-12-20T12:00:00Z",
      last_beat_at: "2026-12-20T12:00:30Z",
      surfaces: ["web"],
    }) as never);
    const queryClient = new QueryClient();
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children);
    const store = makeAuthStore({ id: "u1" });
    renderHook(() => useHeartbeat("web", store, "http://x"), { wrapper });

    await act(async () => {});
    expect(queryClient.getQueryData(ownerPresenceKeys.get("ws-1"))).toEqual({
      state: "online",
      since: "2026-12-20T12:00:00Z",
      lastBeatAt: "2026-12-20T12:00:30Z",
      surfaces: ["web"],
    });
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