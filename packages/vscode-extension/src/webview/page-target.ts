/**
 * Which `@multica/views` page a workspace path mounts (M-741 slice 2).
 *
 * A pure decision, separate from the React tree, so the tests can ask what
 * `docs/folders/<id>` or `agents/new/ai/<id>` mounts without rendering the
 * whole panel. It mirrors `apps/desktop/src/renderer/src/routes.tsx`: the
 * folder path is the Docs home opened on a folder, the agent-creation paths
 * are their own pages, and a route the table accepts but this build cannot
 * mount says so instead of mounting the wrong page (the review found
 * `docs/folders/<id>` mounted a doc literally named "folders").
 */
export type PageTarget =
  | { page: "projects" }
  | { page: "project"; projectId: string }
  | { page: "autopilots" }
  | { page: "autopilot"; autopilotId: string }
  | { page: "runtimes" }
  | { page: "runtime"; runtimeId: string }
  | { page: "runtime-settings"; machineId: string; runtimeId: string }
  | { page: "docs-home"; folderId: string | null }
  | { page: "doc"; docId: string }
  | { page: "doc-history"; docId: string }
  | { page: "skills" }
  | { page: "skill"; skillId: string }
  | { page: "agents" }
  | { page: "agent"; agentId: string }
  | { page: "agent-choose-runtime" }
  | { page: "agent-manual-create" }
  | { page: "agent-created"; agentId: string }
  | { page: "agent-ai-builder"; sessionId: string }
  | { page: "member"; userId: string }
  | { page: "squads" }
  | { page: "squad" }
  | { page: "views" }
  | { page: "apps" }
  | { page: "app"; toolkitSlug: string }
  | { page: "chat" }
  | { page: "settings" }
  | { page: "usage" }
  | { page: "attachment"; attachmentId: string }
  | { page: "unavailable" };

function segment(parts: string[], index: number): string | undefined {
  const value = parts[index];
  return value === undefined ? undefined : decodeURIComponent(value);
}

export function pageTarget(path: string): PageTarget {
  const parts = path.split("/").filter((part) => part !== "");
  const root = parts[0] ?? "";
  const id = segment(parts, 1);
  const last = parts[parts.length - 1] ?? "";

  switch (root) {
    case "projects":
      return id === undefined ? { page: "projects" } : { page: "project", projectId: id };
    case "autopilots":
      return id === undefined
        ? { page: "autopilots" }
        : { page: "autopilot", autopilotId: id };
    case "runtimes": {
      if (id === undefined) return { page: "runtimes" };
      const runtimeId = segment(parts, 3);
      if (parts[2] === "runtime" && runtimeId !== undefined) {
        return { page: "runtime-settings", machineId: id, runtimeId };
      }
      return { page: "runtime", runtimeId: id };
    }
    case "docs": {
      if (id === undefined) return { page: "docs-home", folderId: null };
      // Web: `docs/folders/:id` is the Docs home with that folder open
      // (apps/desktop routes `DocFolderRoute`), not a doc named "folders".
      if (id === "folders") {
        const folderId = segment(parts, 2);
        return folderId === undefined
          ? { page: "docs-home", folderId: null }
          : { page: "docs-home", folderId };
      }
      if (last === "history") return { page: "doc-history", docId: id };
      return { page: "doc", docId: id };
    }
    case "skills":
      return id === undefined ? { page: "skills" } : { page: "skill", skillId: id };
    case "agents": {
      if (id === undefined) return { page: "agents" };
      if (id === "new") {
        const step = parts[2];
        if (step === undefined) return { page: "agent-choose-runtime" };
        if (step === "manual") return { page: "agent-manual-create" };
        if (step === "done") {
          const agentId = segment(parts, 3);
          return agentId === undefined ? { page: "agents" } : { page: "agent-created", agentId };
        }
        if (step === "ai") {
          const sessionId = segment(parts, 3);
          return sessionId === undefined
            ? { page: "agent-choose-runtime" }
            : { page: "agent-ai-builder", sessionId };
        }
        return { page: "unavailable" };
      }
      return { page: "agent", agentId: id };
    }
    case "members": {
      return id === undefined ? { page: "unavailable" } : { page: "member", userId: id };
    }
    case "squads":
      return id === undefined ? { page: "squads" } : { page: "squad" };
    case "views":
      return { page: "views" };
    case "apps":
      return id === undefined ? { page: "apps" } : { page: "app", toolkitSlug: id };
    case "chat":
      return { page: "chat" };
    case "settings":
      return { page: "settings" };
    case "usage":
      return { page: "usage" };
    case "attachments": {
      // `attachments/<id>/preview?name=…&loc=…` — the query is read by the
      // panel (filename and the address the viewer opens at).
      return id === undefined ? { page: "unavailable" } : { page: "attachment", attachmentId: id };
    }
    default:
      return { page: "unavailable" };
  }
}
