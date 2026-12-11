import { describe, expect, it } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { SpaceNav } from "../src/client/space-nav";
import { createTabsStore } from "../src/client/tabs";
import { BOARD_ROUTE, SPACES, type IslandRoute } from "../src/client/navigation";

/**
 * The header's space navigation (M-846): five spaces, the active one marked,
 * and the two destinations the island does not render itself.
 *
 * The rail keeps two rows, so this is the only way to reach Inbox, Decisions
 * and Settings; a press opens the space's root as a tab, exactly like a rail
 * row, so the strip and the header agree.
 */

function memoryStorage() {
  const map = new Map<string, string>();
  return {
    getItem: (key: string) => map.get(key) ?? null,
    setItem: (key: string, value: string) => void map.set(key, value),
    removeItem: (key: string) => void map.delete(key),
  };
}

function store() {
  return createTabsStore({ storage: memoryStorage(), slug: "demo" });
}

function renderNav(route: IslandRoute = BOARD_ROUTE) {
  const tabsStore = store();
  render(<SpaceNav slug="demo" route={route} tabsStore={tabsStore} />);
  return tabsStore;
}

describe("SpaceNav", () => {
  it("names every space and marks the one on screen", () => {
    renderNav({ view: "inbox" });

    const buttons = screen.getAllByRole("button");
    expect(buttons.map((button) => button.getAttribute("data-space"))).toEqual([
      ...SPACES,
    ]);
    expect(
      screen.getByRole("button", { name: /Inbox/ }).getAttribute("data-space-active"),
    ).toBe("");
    expect(
      screen.getByRole("button", { name: /Work/ }).getAttribute("data-space-active"),
    ).toBeNull();
  });

  it("opens a space's root as a tab", () => {
    const tabsStore = renderNav();

    fireEvent.click(screen.getByRole("button", { name: /Decisions/ }));

    const state = tabsStore.getState();
    const active = state.tabs.find((tab) => tab.id === state.activeId);
    expect(active?.url).toBe("/demo/decisions");
  });

  it("links Docs and Automation out to the Multica web page", () => {
    renderNav();

    expect(screen.getByRole("link", { name: /Docs/ }).getAttribute("href")).toBe(
      "/multica/demo/docs",
    );
    expect(
      screen.getByRole("link", { name: /Automation/ }).getAttribute("href"),
    ).toBe("/multica/demo/autopilots");
  });
});
