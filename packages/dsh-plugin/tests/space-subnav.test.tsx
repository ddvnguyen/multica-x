import { render } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { BOARD_ROUTE, type IslandRoute } from "../src/client/navigation";
import {
  RUNTIMES_ROUTE,
  SpaceSubnav,
  spaceOfRoute,
} from "../src/client/space-subnav";

/**
 * The space sub-nav (M-846 B1): the rail's two rows each own a handful of
 * families, listed one level down. The strip must show the active space's
 * families, mark the one on screen, and drive the island's own navigation.
 */

function renderSubnav(route: IslandRoute) {
  const push = vi.fn();
  const view = render(
    <SpaceSubnav slug="demo" route={route} navigation={{ push }} />,
  );
  return { ...view, push, host: view.container };
}

function strip(host: HTMLElement): HTMLElement | null {
  return host.querySelector<HTMLElement>("[data-space-subnav]");
}

function item(host: HTMLElement, id: string): HTMLButtonElement | null {
  return host.querySelector<HTMLButtonElement>(`[data-subnav-item='${id}']`);
}

function itemIds(host: HTMLElement): (string | null)[] {
  return [...host.querySelectorAll("[data-subnav-item]")].map((node) =>
    node.getAttribute("data-subnav-item"),
  );
}

describe("space sub-nav", () => {
  it("lists Work's families and marks the one showing", () => {
    const { host } = renderSubnav(BOARD_ROUTE);

    expect(strip(host)?.getAttribute("data-space-subnav")).toBe("work");
    expect(itemIds(host)).toEqual(["issues", "inbox"]);
    expect(item(host, "issues")?.getAttribute("aria-current")).toBe("page");
    expect(item(host, "inbox")?.getAttribute("aria-current")).toBeNull();
  });

  it("lists Team's families, with Skills marked on a skill route", () => {
    const { host } = renderSubnav({ view: "skills" });

    expect(strip(host)?.getAttribute("data-space-subnav")).toBe("team");
    expect(itemIds(host)).toEqual(["agents", "skills", "runtimes"]);
    expect(item(host, "skills")?.getAttribute("aria-current")).toBe("page");
    expect(item(host, "agents")?.getAttribute("aria-current")).toBeNull();
  });

  it("marks Runtimes on the settings tab that owns the device page", () => {
    const { host } = renderSubnav(RUNTIMES_ROUTE);
    expect(item(host, "runtimes")?.getAttribute("aria-current")).toBe("page");

    const detail = renderSubnav({ view: "runtime", machineId: "box" });
    expect(item(detail.host, "runtimes")?.getAttribute("aria-current")).toBe("page");
  });

  it("navigates through the island's adapter", () => {
    const work = renderSubnav(BOARD_ROUTE);
    work.host.querySelector<HTMLButtonElement>("[data-subnav-item='inbox']")?.click();
    expect(work.push).toHaveBeenCalledWith("/demo/inbox");

    const team = renderSubnav({ view: "agents" });
    team.host.querySelector<HTMLButtonElement>("[data-subnav-item='runtimes']")?.click();
    expect(team.push).toHaveBeenCalledWith("/demo/settings?tab=runtimes");
  });

  it("shows nothing for the families that move to the header in B2", () => {
    expect(spaceOfRoute({ view: "chat" })).toBeNull();
    expect(spaceOfRoute({ view: "decisions" })).toBeNull();

    const { host } = renderSubnav({ view: "chat" });
    expect(strip(host)).toBeNull();
  });
});
