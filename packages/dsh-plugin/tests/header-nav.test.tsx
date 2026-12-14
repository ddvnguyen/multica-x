import { act, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { setDecisionPendingCount } from "../src/client/decisions-badge-store";
import { HEADER_DESTINATIONS, HeaderNav } from "../src/client/header-nav";
import { BOARD_ROUTE, type IslandRoute } from "../src/client/navigation";

/**
 * The header's destinations (M-846 B2): Docs, Automation, Settings, Chat and
 * Decisions open from the strip beside the side-panel toggle, each marks the
 * page it owns, and Decisions carries the pending count (M-253) as a badge.
 */

function renderNav(route: IslandRoute) {
  const push = vi.fn();
  const view = render(<HeaderNav slug="demo" route={route} navigation={{ push }} />);
  return { ...view, push, host: view.container };
}

function item(host: HTMLElement, family: string): HTMLButtonElement | null {
  return host.querySelector<HTMLButtonElement>(`[data-header-nav-item='${family}']`);
}

function badge(host: HTMLElement): HTMLElement | null {
  return host.querySelector<HTMLElement>("[data-header-nav-badge]");
}

afterEach(() => {
  setDecisionPendingCount(0);
});

describe("header nav", () => {
  it("shows the five destinations in order", () => {
    const { host } = renderNav(BOARD_ROUTE);
    const ids = [...host.querySelectorAll("[data-header-nav-item]")].map((node) =>
      node.getAttribute("data-header-nav-item"),
    );

    expect(ids).toEqual(["docs", "autopilots", "settings", "chat", "decisions"]);
    expect(HEADER_DESTINATIONS.map((d) => d.label)).toEqual([
      "Docs",
      "Automation",
      "Settings",
      "Chat",
      "Decisions",
    ]);
  });

  it("marks the family on screen and leaves the others plain", () => {
    const { host } = renderNav({ view: "doc", docId: "d1" });

    expect(item(host, "docs")?.getAttribute("aria-current")).toBe("page");
    expect(item(host, "settings")?.getAttribute("aria-current")).toBeNull();
    expect(item(host, "decisions")?.getAttribute("aria-current")).toBeNull();
  });

  it("marks Settings for the Runtimes tab, which is a Settings page", () => {
    const { host } = renderNav({ view: "settings", query: "tab=runtimes" });

    expect(item(host, "settings")?.getAttribute("aria-current")).toBe("page");
  });

  it("pushes the family root of the button pressed", () => {
    const { host, push } = renderNav(BOARD_ROUTE);

    item(host, "docs")?.click();
    expect(push).toHaveBeenLastCalledWith("/demo/docs");

    item(host, "autopilots")?.click();
    expect(push).toHaveBeenLastCalledWith("/demo/autopilots");

    item(host, "chat")?.click();
    expect(push).toHaveBeenLastCalledWith("/demo/chat");

    item(host, "decisions")?.click();
    expect(push).toHaveBeenLastCalledWith("/demo/decisions");
  });

  it("keeps a hub button out of the strip's active state on a foreign page", () => {
    const { host } = renderNav(BOARD_ROUTE);

    for (const family of ["docs", "autopilots", "settings", "chat", "decisions"]) {
      expect(item(host, family)?.getAttribute("aria-current")).toBeNull();
    }
  });

  it("draws the pending Decisions count and clears it at zero", () => {
    const { host } = renderNav(BOARD_ROUTE);
    expect(badge(host)).toBeNull();

    act(() => setDecisionPendingCount(7));
    expect(badge(host)?.textContent).toBe("7");

    act(() => setDecisionPendingCount(140));
    expect(badge(host)?.textContent).toBe("99+");

    act(() => setDecisionPendingCount(0));
    expect(badge(host)).toBeNull();
  });
});
