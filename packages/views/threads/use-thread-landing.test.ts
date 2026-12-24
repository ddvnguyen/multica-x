// @vitest-environment jsdom
import { renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useThreadLanding } from "./use-thread-landing";

const items = ["a", "b", "c"].map((id) => ({ kind: "comment", id }));

function open(lastRead: string | null, newestFirst = false) {
  window.localStorage.clear();
  if (lastRead) window.localStorage.setItem("mmx.thread-read:t1", lastRead);
  const scrollToIndex = vi.fn();
  const virtuosoRef = { current: { scrollToIndex } as never };
  const list = newestFirst ? [...items].reverse() : items;
  renderHook(() =>
    useThreadLanding({ enabled: true, issueId: "t1", items: list, newestFirst, ready: true, virtuosoRef }),
  );
  vi.runAllTimers();
  return scrollToIndex.mock.lastCall?.[0];
}

describe("useThreadLanding", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("lands on the latest comment on a first visit", () => {
    expect(open(null)).toEqual({ index: 2, align: "end" });
    expect(open(null, true)).toEqual({ index: 0, align: "start" });
  });

  it("lands on the last read comment when there are newer ones", () => {
    expect(open("a")).toEqual({ index: 0, align: "start" });
    expect(open("a", true)).toEqual({ index: 2, align: "end" });
  });

  it("remembers the latest comment as read", () => {
    open("a");
    expect(window.localStorage.getItem("mmx.thread-read:t1")).toBe("c");
  });
});
