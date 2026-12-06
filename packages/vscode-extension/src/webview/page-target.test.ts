// @vitest-environment node
import { describe, expect, it } from "vitest";
import { pageTarget } from "./page-target";

/**
 * What each accepted path mounts (M-741 slice 2 review). These are the mounts
 * that were wrong when the route table keyed on the first segment only.
 */
describe("pageTarget", () => {
  it("mounts a docs folder as the Docs home on that folder", () => {
    expect(pageTarget("docs/folders/01a2")).toEqual({ page: "docs-home", folderId: "01a2" });
    expect(pageTarget("docs/folders")).toEqual({ page: "docs-home", folderId: null });
    expect(pageTarget("docs")).toEqual({ page: "docs-home", folderId: null });
    expect(pageTarget("docs/01a2")).toEqual({ page: "doc", docId: "01a2" });
    expect(pageTarget("docs/01a2/history")).toEqual({ page: "doc-history", docId: "01a2" });
  });

  it("mounts the agent creation flow's own pages", () => {
    expect(pageTarget("agents")).toEqual({ page: "agents" });
    expect(pageTarget("agents/new")).toEqual({ page: "agent-choose-runtime" });
    expect(pageTarget("agents/new/manual")).toEqual({ page: "agent-manual-create" });
    expect(pageTarget("agents/new/ai/s1")).toEqual({ page: "agent-ai-builder", sessionId: "s1" });
    expect(pageTarget("agents/new/done/a1")).toEqual({ page: "agent-created", agentId: "a1" });
    expect(pageTarget("agents/new/elsewhere")).toEqual({ page: "unavailable" });
    expect(pageTarget("agents/01a2")).toEqual({ page: "agent", agentId: "01a2" });
  });

  it("mounts runtimes, their detail and their settings", () => {
    expect(pageTarget("runtimes")).toEqual({ page: "runtimes" });
    expect(pageTarget("runtimes/m1")).toEqual({ page: "runtime", runtimeId: "m1" });
    expect(pageTarget("runtimes/m1/runtime/r1")).toEqual({
      page: "runtime-settings",
      machineId: "m1",
      runtimeId: "r1",
    });
  });

  it("mounts the attachment preview and its query is the caller's", () => {
    expect(pageTarget("attachments/att-1/preview")).toEqual({
      page: "attachment",
      attachmentId: "att-1",
    });
  });

  it("mounts the list and detail pages of every other root", () => {
    expect(pageTarget("projects")).toEqual({ page: "projects" });
    expect(pageTarget("projects/p1")).toEqual({ page: "project", projectId: "p1" });
    expect(pageTarget("squads")).toEqual({ page: "squads" });
    expect(pageTarget("squads/s1")).toEqual({ page: "squad" });
    expect(pageTarget("settings")).toEqual({ page: "settings" });
    expect(pageTarget("chat")).toEqual({ page: "chat" });
    expect(pageTarget("nope")).toEqual({ page: "unavailable" });
  });

  it("decodes an encoded id", () => {
    expect(pageTarget("issues/..%2Fx")).toEqual({ page: "unavailable" });
    expect(pageTarget("skills/a%20b")).toEqual({ page: "skill", skillId: "a b" });
  });
});
