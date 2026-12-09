// @vitest-environment node
import { describe, expect, it } from "vitest";
import { issueTabTitle, panelKey, panelTitle, parseRoute, routePath, sidebarActivePath, singletonPath, splitRoutePath } from "./routes";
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

  it("reads the singleton views with no depth", () => {
    expect(parseRoute("/multica/inbox")).toEqual({ view: "inbox" });
    expect(parseRoute("/multica/decisions?state=answered")).toEqual({
      view: "decisions",
      query: "state=answered",
    });
    expect(parseRoute("/multica/my-issues")).toEqual({ view: "my-issues" });
  });
  it("reads every page the route table knows, by path", () => {
    // M-741 slice 2: the side bar and in-app links reach these as tabs.
    expect(parseRoute("/multica/projects")).toEqual({ view: "page", path: "projects" });
    expect(parseRoute("/multica/agents/01a2abcd")).toEqual({
      view: "page",
      path: "agents/01a2abcd",
    });
    expect(parseRoute("/multica/squads?filter=mine")).toEqual({
      view: "page",
      path: "squads",
      query: "filter=mine",
    });
    expect(parseRoute("/multica/docs/01a2abcd/history")).toEqual({
      view: "page",
      path: "docs/01a2abcd/history",
    });
    expect(parseRoute("/multica/settings")).toEqual({ view: "page", path: "settings" });
    expect(parseRoute("/multica/chat")).toEqual({ view: "page", path: "chat" });
    expect(parseRoute("/multica/attachments/att-1/preview")).toEqual({
      view: "page",
      path: "attachments/att-1/preview",
    });
  });

  it("reads an issue's deliverable as the same issue, on that version", () => {
    expect(parseRoute("/multica/issues/M-1/deliverables/report.md")).toEqual({
      view: "issue",
      issueId: "M-1",
      deliverable: "report.md",
    });
    expect(parseRoute("/multica/issues/M-1/deliverables")).toBeNull();
  });

  it("refuses anything it cannot show", () => {
    expect(parseRoute("/multica/nope")).toBeNull();
    expect(parseRoute("/multica/inbox/thread-1")).toBeNull();
    expect(parseRoute("/multica/issues/M-719/extra")).toBeNull();
    expect(parseRoute("/multica")).toBeNull();
    expect(parseRoute("")).toBeNull();
  });
});

describe("routePath", () => {
  it("round-trips through parseRoute", () => {
    for (const route of [
      { view: "board" as const },
      { view: "board" as const, query: "view=list" },
      { view: "inbox" as const },
      { view: "decisions" as const, query: "state=answered" },
      { view: "my-issues" as const },
      { view: "issue" as const, issueId: "M-719" },
      { view: "issue" as const, issueId: "M-719", deliverable: "report.md" },
      { view: "page" as const, path: "projects" },
      { view: "page" as const, path: "settings" },
      { view: "page" as const, path: "skills/01a2abcd", query: "tab=files" },
    ]) {
      expect(parseRoute(routePath("multica", route))).toEqual(route);
    }
  });

  it("renders singletons under their own segment", () => {
    expect(singletonPath("board")).toBe("issues");
    expect(singletonPath("inbox")).toBe("inbox");
    expect(singletonPath("decisions")).toBe("decisions");
    expect(singletonPath("my-issues")).toBe("my-issues");
  });
});

describe("panelKey", () => {
  it("gives every singleton one panel and each issue its own", () => {
    expect(panelKey({ view: "board", query: "a=1" })).toBe("board");
    expect(panelKey({ view: "inbox" })).toBe("inbox");
    expect(panelKey({ view: "decisions" })).toBe("decisions");
    expect(panelKey({ view: "my-issues" })).toBe("my-issues");
    expect(panelKey({ view: "issue", issueId: "M-719" })).toBe("issue:M-719");
    expect(panelKey({ view: "issue", issueId: "M-720" })).not.toBe(
      panelKey({ view: "issue", issueId: "M-719" }),
    );
  });

  it("gives each page path one panel and titles it by its noun", () => {
    expect(panelKey({ view: "page", path: "projects" })).toBe("page:projects");
    expect(panelKey({ view: "page", path: "squads/a" })).not.toBe(
      panelKey({ view: "page", path: "squads/b" }),
    );
    expect(panelKey({ view: "page", path: "settings", query: "x=1" })).toBe(
      panelKey({ view: "page", path: "settings" }),
    );
    expect(panelTitle({ view: "page", path: "projects" })).toBe("Multica Projects");
    expect(panelTitle({ view: "page", path: "settings" })).toBe("Multica Settings");
    expect(panelTitle({ view: "page", path: "docs/01a2abcd" })).toBe("Multica Doc 01a2abcd");
    expect(panelTitle({ view: "page", path: "docs/01a2abcd/history" })).toBe(
      "Multica Doc history",
    );
    expect(panelTitle({ view: "page", path: "attachments/a/preview" })).toBe(
      "Multica Attachment",
    );
    expect(panelTitle({ view: "page", path: "agents/new" })).toBe("Multica New agent");
    expect(panelTitle({ view: "page", path: "agents/new/manual" })).toBe("Multica New agent");
    expect(panelTitle({ view: "page", path: "agents/new/done/a1" })).toBe(
      "Multica Agent created",
    );
    expect(panelTitle({ view: "page", path: "docs/folders/f1" })).toBe("Multica Doc folder");
  });

  it("titles issue tabs with the identifier and the title", () => {
    expect(panelTitle({ view: "inbox" })).toBe("Multica Inbox");
    expect(panelTitle({ view: "decisions" })).toBe("Multica Decisions");
    expect(panelTitle({ view: "my-issues" })).toBe("Multica My issues");
    expect(panelTitle({ view: "issue", issueId: "M-719" })).toBe("M-719");
    expect(issueTabTitle("M-719")).toBe("Multica M-719");
    expect(issueTabTitle("M-719", "Fix the crash")).toBe("M-719 · Fix the crash");
    expect(issueTabTitle("M-719", "  ")).toBe("Multica M-719");
  });
});

describe("sidebarActivePath", () => {
  it("keeps the query out of the pathname the panel matches rows against", () => {
    expect(splitRoutePath("/moct/inbox?issue=B")).toEqual({
      pathname: "/moct/inbox",
      search: "issue=B",
    });
    expect(splitRoutePath("/moct/issues")).toEqual({ pathname: "/moct/issues", search: "" });
    expect(
      sidebarActivePath({ view: "inbox", query: "issue=B" }, "moct", "moct"),
    ).toEqual({ pathname: "/moct/inbox", search: "issue=B" });
  });

  it("reports an empty path when no Multica tab is open", () => {
    expect(sidebarActivePath(null, "moct", "")).toEqual({ pathname: "", search: "" });
  });
});
