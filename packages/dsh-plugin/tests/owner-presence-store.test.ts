import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  attachOwnerPresenceBadge,
  getOwnerPresence,
  setOwnerPresence,
  subscribeOwnerPresence,
} from "../src/client/owner-presence-store";

describe("owner-presence store", () => {
  let node: HTMLSpanElement;

  beforeEach(() => {
    node = document.createElement("span");
    setOwnerPresence(undefined);
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  it("starts neutral and stays neutral on a missing read", () => {
    const listener = vi.fn();
    subscribeOwnerPresence(listener);
    setOwnerPresence(undefined);
    expect(listener).not.toHaveBeenCalled();
    expect(getOwnerPresence().state).toBe("unknown");
  });

  it("paints online and offline states with accessible labels and timestamps", () => {
    const detach = attachOwnerPresenceBadge(node);
    expect(node.dataset.ownerPresence).toBe("unknown");
    expect(node.getAttribute("aria-label")).toBe("Owner status unknown");

    setOwnerPresence({
      state: "online",
      since: "2026-12-16T16:21:21.588Z",
      lastBeatAt: "2026-12-16T16:32:33.906Z",
      surfaces: ["dsh-plugin"],
    });
    expect(node.dataset.ownerPresence).toBe("online");
    expect(node.getAttribute("aria-label")).toBe("Owner online");
    expect(node.title).toContain("2026-12-16T16:21:21.588Z");
    expect(node.style.opacity).toBe("1");

    setOwnerPresence({ state: "offline", since: "2026-12-16T16:38:41.779Z", lastBeatAt: null, surfaces: [] });
    expect(node.dataset.ownerPresence).toBe("offline");
    expect(node.getAttribute("aria-label")).toBe("Owner offline");

    detach();
  });

  it("does not repaint listeners on an unchanged snapshot", () => {
    const listener = vi.fn();
    subscribeOwnerPresence(listener);
    const snapshot = { state: "online" as const, since: null, lastBeatAt: null, surfaces: [] };
    setOwnerPresence(snapshot);
    setOwnerPresence({ ...snapshot });
    expect(listener).toHaveBeenCalledTimes(1);
  });
});
