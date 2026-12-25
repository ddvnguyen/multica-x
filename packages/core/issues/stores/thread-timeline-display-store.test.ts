// @vitest-environment jsdom
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import { useThreadTimelineDisplayStore } from "./thread-timeline-display-store";
import { useTimelineDisplayStore } from "./timeline-display-store";

beforeAll(() => {
  if (typeof globalThis.localStorage?.setItem !== "function") {
    const values = new Map<string, string>();
    const storage: Storage = {
      get length() { return values.size; },
      clear: () => values.clear(),
      getItem: (k) => values.get(k) ?? null,
      key: (i) => Array.from(values.keys())[i] ?? null,
      removeItem: (k) => { values.delete(k); },
      setItem: (k, v) => { values.set(k, v); },
    };
    Object.defineProperty(globalThis, "localStorage", { configurable: true, value: storage });
    Object.defineProperty(window, "localStorage", { configurable: true, value: storage });
  }
});

describe("thread timeline display store", () => {
  beforeEach(() => {
    useThreadTimelineDisplayStore.setState({ order: "oldest-first" });
    useTimelineDisplayStore.setState({ order: "oldest-first" });
  });

  it("defaults to oldest-first", () => {
    expect(useThreadTimelineDisplayStore.getState().order).toBe("oldest-first");
  });

  it("toggleOrder flips between the two orders", () => {
    useThreadTimelineDisplayStore.getState().toggleOrder();
    expect(useThreadTimelineDisplayStore.getState().order).toBe("newest-first");
    useThreadTimelineDisplayStore.getState().toggleOrder();
    expect(useThreadTimelineDisplayStore.getState().order).toBe("oldest-first");
  });

  it("toggling the thread order leaves the issue order unchanged", () => {
    // Both start oldest-first (beforeEach). Toggling thread must not touch issue.
    useThreadTimelineDisplayStore.getState().toggleOrder();
    expect(useThreadTimelineDisplayStore.getState().order).toBe("newest-first");
    expect(useTimelineDisplayStore.getState().order).toBe("oldest-first");
  });

  it("toggling the issue order leaves the thread order unchanged", () => {
    useTimelineDisplayStore.getState().toggleOrder();
    expect(useTimelineDisplayStore.getState().order).toBe("newest-first");
    expect(useThreadTimelineDisplayStore.getState().order).toBe("oldest-first");
  });
});
