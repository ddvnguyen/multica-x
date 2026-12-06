// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import {
  OPEN_ISSUE_KEY_COMMAND,
  findIssueMentions,
  issueKeyDocumentLinkProvider,
  issueKeyTerminalLinkProvider,
  openIssueBeside,
} from "./issue-links";

describe("findIssueMentions", () => {
  it("finds keys with offsets", () => {
    expect(findIssueMentions("fix M-123 and MOCT-456 today")).toEqual([
      { key: "M-123", start: 4, length: 5 },
      { key: "MOCT-456", start: 14, length: 8 },
    ]);
  });

  it("ignores lowercase and bare numbers", () => {
    expect(findIssueMentions("m-123 M- 123 abc")).toEqual([]);
  });
});

describe("openIssueBeside", () => {
  it("opens beside without stealing focus", async () => {
    const open = vi.fn(async () => {});
    await openIssueBeside(open, "M-123");
    expect(open).toHaveBeenCalledWith(
      { view: "issue", issueId: "M-123" },
      { beside: true, activate: false },
    );
  });
});

describe("document links", () => {
  it("links each mention through the open-issue command", () => {
    const document = {
      lineCount: 2,
      lineAt: (line: number) => ({ text: ["see M-1 here", "no keys"][line] ?? "" }),
    } as never;
    const links = issueKeyDocumentLinkProvider().provideDocumentLinks(document, undefined as never);
    expect(Array.isArray(links)).toBe(true);
    const [link] = links as Array<{ target: { toString(): string }; tooltip?: string }>;
    expect(link?.target.toString()).toContain(OPEN_ISSUE_KEY_COMMAND);
    expect(link?.target.toString()).toContain(encodeURIComponent(JSON.stringify(["M-1"])));
    expect(link?.tooltip).toBe("Open M-1 beside code");
  });
});

describe("terminal links", () => {
  it("detects keys and opens them beside code", async () => {
    const open = vi.fn(async () => {});
    const provider = issueKeyTerminalLinkProvider(open);
    const token = { isCancellationRequested: false, onCancellationRequested: () => ({ dispose: () => {} }) } as never;
    const links = (await provider.provideTerminalLinks({ line: "failed on M-9", terminal: {} } as never, token)) ?? [];
    expect(links).toHaveLength(1);
    expect(links[0]?.tooltip).toBe("Open M-9 beside code");
    await provider.handleTerminalLink(links[0]!);
    expect(open).toHaveBeenCalledWith({ view: "issue", issueId: "M-9" }, { beside: true, activate: false });
  });

  it("ignores foreign links", async () => {
    const open = vi.fn(async () => {});
    const provider = issueKeyTerminalLinkProvider(open);
    await provider.handleTerminalLink({ startIndex: 0, length: 1 } as never);
    expect(open).not.toHaveBeenCalled();
  });
});
