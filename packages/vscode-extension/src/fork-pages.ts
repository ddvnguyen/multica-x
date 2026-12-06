import { type ComponentType, lazy } from "react";

/**
 * The page half of the fork gateway (M-761).
 *
 * Every page renders behind `React.lazy` so the entry chunk a side bar or a
 * board tab parses first carries only the shell (`fork-core.ts`): the
 * settings/agents/runtimes graphs load when a tab actually mounts them.
 * The sidebar entry never imports this module at all — its surface is the
 * space panel, which ships in the shell.
 *
 * `scripts/check-fork-entry.mjs` keeps `@multica/*` inside `fork-*.ts` only.
 */

function page<P>(loader: () => Promise<{ default: ComponentType<P> }>): ComponentType<P> {
  // `lazy` needs a module with a default export; the fork's pages are named
  // exports, so adapt at the boundary and keep the call sites unchanged.
  return lazy(loader);
}

type AnyProps = Record<string, never>;
// Board and issue: the two routes panels mount directly (not via PageRoute).
export const IssuesPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/issues/components").then((m) => ({ default: m.IssuesPage })),
);
export const IssueDetailRoute: ComponentType<{
  routeId: string;
  deliverable?: string;
}> = page(() =>
  import("@multica/views/issues/components").then((m) => ({ default: m.IssueDetailRoute })),
);

// Singleton lists.
export const InboxPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/inbox").then((m) => ({ default: m.InboxPage })),
);
export const DecisionsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/decisions").then((m) => ({ default: m.DecisionsPage })),
);
export const MyIssuesPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/my-issues").then((m) => ({ default: m.MyIssuesPage })),
);
export const AllViewsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/issue-views").then((m) => ({ default: m.AllViewsPage })),
);

// M-741 slice 2: every other page the web app routes, one tab each.
export const ProjectsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/projects/components").then((m) => ({ default: m.ProjectsPage })),
);
export const ProjectDetail: ComponentType<{ projectId: string }> = page(() =>
  import("@multica/views/projects/components").then((m) => ({ default: m.ProjectDetail })),
);
export const AutopilotsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/autopilots/components").then((m) => ({ default: m.AutopilotsPage })),
);
export const AutopilotDetailPage: ComponentType<{ autopilotId: string }> = page(() =>
  import("@multica/views/autopilots/components").then((m) => ({
    default: m.AutopilotDetailPage,
  })),
);
export const RuntimesPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/runtimes").then((m) => ({ default: m.RuntimesPage })),
);
export const RuntimeDetailPage: ComponentType<{ runtimeId: string }> = page(() =>
  import("@multica/views/runtimes").then((m) => ({ default: m.RuntimeDetailPage })),
);
export const RuntimeSettingsPage: ComponentType<{ machineId: string; runtimeId: string }> = page(
  () => import("@multica/views/runtimes").then((m) => ({ default: m.RuntimeSettingsPage })),
);
export const DocsHomePage: ComponentType<{ folderId: string | null }> = page(() =>
  import("@multica/views/docs").then((m) => ({ default: m.DocsHomePage })),
);
export const DocPage: ComponentType<{ docId: string }> = page(() =>
  import("@multica/views/docs").then((m) => ({ default: m.DocPage })),
);
export const DocHistoryPage: ComponentType<{ docId: string }> = page(() =>
  import("@multica/views/docs").then((m) => ({ default: m.DocHistoryPage })),
);
export const SkillsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/skills").then((m) => ({ default: m.SkillsPage })),
);
export const SkillDetailPage: ComponentType<{ skillId: string }> = page(() =>
  import("@multica/views/skills").then((m) => ({ default: m.SkillDetailPage })),
);
export const AgentsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/agents").then((m) => ({ default: m.AgentsPage })),
);
export const AgentDetailPage: ComponentType<{ agentId: string }> = page(() =>
  import("@multica/views/agents").then((m) => ({ default: m.AgentDetailPage })),
);
export const ChooseRuntimePage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/agents/choose-runtime-page").then((m) => ({
    default: m.ChooseRuntimePage,
  })),
);
export const ManualCreateAgentPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/agents/manual-create-agent-page").then((m) => ({
    default: m.ManualCreateAgentPage,
  })),
);
export const AgentCreatedPage: ComponentType<{ agentId: string }> = page(() =>
  import("@multica/views/agents/agent-created-page").then((m) => ({
    default: m.AgentCreatedPage,
  })),
);
export const AiBuilderSessionPage: ComponentType<{ sessionId: string }> = page(() =>
  import("@multica/views/agents/ai-builder-session-page").then((m) => ({
    default: m.AiBuilderSessionPage,
  })),
);
export const MemberDetailPage: ComponentType<{ userId: string }> = page(() =>
  import("@multica/views/members").then((m) => ({ default: m.MemberDetailPage })),
);
export const SquadsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/squads/components").then((m) => ({ default: m.SquadsPage })),
);
export const SquadDetailPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/squads/components").then((m) => ({ default: m.SquadDetailPage })),
);
export const AppsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/apps").then((m) => ({ default: m.AppsPage })),
);
export const AppDetailPage: ComponentType<{ toolkitSlug: string }> = page(() =>
  import("@multica/views/apps").then((m) => ({ default: m.AppDetailPage })),
);
export const ChatPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/chat").then((m) => ({ default: m.ChatPage })),
);
export const SettingsPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/settings").then((m) => ({ default: m.SettingsPage })),
);
export const DashboardPage: ComponentType<AnyProps> = page(() =>
  import("@multica/views/dashboard").then((m) => ({ default: m.DashboardPage })),
);
export const AttachmentPreviewPage: ComponentType<{
  attachmentId: string;
  filename?: string;
  initialAddress?: string;
}> = page(() =>
  import("@multica/views/attachments").then((m) => ({ default: m.AttachmentPreviewPage })),
);

// Dialogs every surface opens from collection rows and detail headers.
export const ModalRegistry: ComponentType<AnyProps> = page(() =>
  import("@multica/views/modals/registry").then((m) => ({ default: m.ModalRegistry })),
);
