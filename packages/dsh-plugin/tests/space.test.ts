import { describe, expect, it } from "vitest";
import { BOARD_ROUTE } from "../src/client/navigation";
import { PANEL_OF_FAMILY, RUNTIMES_ROUTE, spaceOfRoute, SPACE_PANEL_ID } from "../src/client/space";

/**
 * M-909: the space panel beside the page is the fork's own side bar, chosen by
 * the active route's space. These are the two contracts the island keeps: which
 * space's panel renders, and which rail row stays selected for each family.
 */

describe("spaceOfRoute", () => {
  it("maps the Work families", () => {
    expect(spaceOfRoute(BOARD_ROUTE)).toBe("work");
    expect(spaceOfRoute({ view: "issue", issueId: "x" })).toBe("work");
    expect(spaceOfRoute({ view: "inbox" })).toBe("work");
  });

  it("maps the Team families, including the Runtimes settings tab", () => {
    expect(spaceOfRoute({ view: "agents" })).toBe("team");
    expect(spaceOfRoute({ view: "skills" })).toBe("team");
    expect(spaceOfRoute(RUNTIMES_ROUTE)).toBe("team");
    expect(spaceOfRoute({ view: "runtime", machineId: "box" })).toBe("team");
  });

  it("maps Docs and Autopilots to their own upstream panels", () => {
    expect(spaceOfRoute({ view: "docs" })).toBe("docs");
    expect(spaceOfRoute({ view: "doc", docId: "x" })).toBe("docs");
    expect(spaceOfRoute({ view: "autopilots" })).toBe("autopilots");
  });

  it("has no panel for the pages that own their list column", () => {
    expect(spaceOfRoute({ view: "chat" })).toBeNull();
    expect(spaceOfRoute({ view: "decisions" })).toBeNull();
  });
});

describe("PANEL_OF_FAMILY", () => {
  it("sends every island family to the rail row of its space", () => {
    const entries = [...PANEL_OF_FAMILY.entries()].sort();
    expect(entries).toEqual(
      [
        ["agents", SPACE_PANEL_ID.team],
        ["inbox", SPACE_PANEL_ID.work],
        ["issues", SPACE_PANEL_ID.work],
        ["settings", SPACE_PANEL_ID.team],
        ["skills", SPACE_PANEL_ID.team],
      ].sort(),
    );
  });
});
