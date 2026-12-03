// @vitest-environment node
import { describe, expect, it } from "vitest";
import { panelKey, parseRoute, routePath } from "./routes";

describe("parseRoute", () => {
  it("reads the board and its query", () => {
    expect(parseRoute("/multica/issues")).toEqual({ view: "board" });
    expect(parseRoute("/multica/issues?view=board&assignee=me")).toEqual({
      view: "board",
      query: "view=board&assignee=me",
    });
  });

  it("reads an issue by key and by uuid", () => {
    expect(parseRoute("/multica/issues/M-719")).toEqual({
      view: "issue",
      issueId: "M-719",
    });
    expect(
      parseRoute("/multica/issues/01a23b0c-b094-7688-8515-d67991c52f67"),
    ).toEqual({
      view: "issue",
      issueId: "01a23b0c-b094-7688-8515-d67991c52f67",
    });
  });

  it("decodes an encoded key and keeps the query", () => {
    expect(parseRoute("/multica/issues/M%2D719?tab=activity")).toEqual({
      view: "issue",
      issueId: "M-719",
      query: "tab=activity",
    });
  });

  it("ignores a fragment", () => {
    expect(parseRoute("/multica/issues#comment-1")).toEqual({ view: "board" });
  });

  it("refuses anything it cannot show", () => {
    expect(parseRoute("/multica/agents")).toBeNull();
    expect(parseRoute("/multica/issues/M-719/extra")).toBeNull();
    expect(parseRoute("")).toBeNull();
  });
});

describe("routePath", () => {
  it("round-trips through parseRoute", () => {
    for (const route of [
      { view: "board" as const },
      { view: "board" as const, query: "view=list" },
      { view: "issue" as const, issueId: "M-719" },
    ]) {
      expect(parseRoute(routePath("multica", route))).toEqual(route);
    }
  });
});

describe("panelKey", () => {
  it("gives the board one panel and each issue its own", () => {
    expect(panelKey({ view: "board", query: "a=1" })).toBe("board");
    expect(panelKey({ view: "issue", issueId: "M-719" })).toBe("issue:M-719");
    expect(panelKey({ view: "issue", issueId: "M-720" })).not.toBe(
      panelKey({ view: "issue", issueId: "M-719" }),
    );
  });
});
