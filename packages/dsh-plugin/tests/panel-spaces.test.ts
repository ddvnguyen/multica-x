import { describe, expect, it } from "vitest";
import { BOARD_ROUTE, type IslandRoute } from "../src/client/navigation";
import {
  PANEL_OF_FAMILY,
  panelSpaceForRoute,
} from "../src/client/panel-spaces";

/**
 * The upstream side-bar panel mapping (M-846 Slice A).
 *
 * The rail is two rows, and the panel beside the page is the upstream one:
 * `panelSpaceForRoute` reads the active route through the fork's own
 * `spaceForPath`, so the island shows exactly the panel the web app would —
 * including the `/runtimes/...` detail, which the web maps to the team space.
 * The shell highlight keeps its own family-level map because Docs, Autopilots,
 * Decisions and Chat have a space (or none) but no rail row.
 */

function route(view: IslandRoute["view"]): IslandRoute {
  switch (view) {
    case "board":
      return BOARD_ROUTE;
    case "issue":
      return { view: "issue", issueId: "MUL-1" };
    case "project":
      return { view: "project", projectId: "project-1" };
    case "agents":
      return { view: "agents" };
    case "agent":
      return { view: "agent", agentId: "agent-1" };
    case "skills":
      return { view: "skills" };
    case "inbox":
      return { view: "inbox" };
    case "threads":
      return { view: "threads" };
    case "decisions":
      return { view: "decisions" };
    case "chat":
      return { view: "chat" };
    case "settings":
      return { view: "settings" };
    case "docs":
      return { view: "docs" };
    case "autopilots":
      return { view: "autopilots" };
    default:
      throw new Error(`unreachable in this file: ${view}`);
  }
}

describe("panelSpaceForRoute", () => {
  it("shows the Work panel on the board, an issue, a project, the inbox and threads", () => {
    expect(panelSpaceForRoute("demo", route("board"))).toBe("work");
    expect(panelSpaceForRoute("demo", route("issue"))).toBe("work");
    expect(panelSpaceForRoute("demo", route("project"))).toBe("work");
    expect(panelSpaceForRoute("demo", route("inbox"))).toBe("work");
    expect(panelSpaceForRoute("demo", route("threads"))).toBe("work");
  });

  it("shows the Team panel on agents, an agent and skills", () => {
    expect(panelSpaceForRoute("demo", route("agents"))).toBe("team");
    expect(panelSpaceForRoute("demo", route("agent"))).toBe("team");
    expect(panelSpaceForRoute("demo", route("skills"))).toBe("team");
  });

  it("shows the Team panel on the runtimes detail, like the web app", () => {
    expect(
      panelSpaceForRoute("demo", { view: "runtime", machineId: "box" }),
    ).toBe("team");
    expect(
      panelSpaceForRoute("demo", {
        view: "runtime-settings",
        machineId: "box",
        runtimeId: "rt-1",
      }),
    ).toBe("team");
  });

  it("shows the Docs and Autopilots panels on their pages", () => {
    expect(panelSpaceForRoute("demo", route("docs"))).toBe("docs");
    expect(panelSpaceForRoute("demo", route("autopilots"))).toBe("autopilots");
  });

  it("shows no panel on settings, chat and decisions", () => {
    expect(panelSpaceForRoute("demo", route("settings"))).toBeNull();
    expect(panelSpaceForRoute("demo", route("chat"))).toBeNull();
    expect(panelSpaceForRoute("demo", route("decisions"))).toBeNull();
  });
});

describe("PANEL_OF_FAMILY", () => {
  it("sends every family in a space to that space's row", () => {
    expect([...PANEL_OF_FAMILY.entries()].sort()).toEqual(
      [
        ["agents", "multica-team"],
        ["inbox", "multica"],
        ["issues", "multica"],
        ["settings", "multica-team"],
        ["skills", "multica-team"],
        ["threads", "multica"],
      ].sort(),
    );
  });
});
