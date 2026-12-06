/**
 * The one module through which the webview reaches the Multica fork.
 *
 * `scripts/check-fork-entry.mjs` fails the build when any other file under
 * `src` imports an `@multica/*` specifier, and checks that every specifier here
 * is a public package export. That is the provenance gate: the extension
 * depends on the fork's published surface, not on whatever a file happens to
 * export, so a refactor of the fork's internals can never silently reach the
 * panels.
 */

// Providers and platform state.
export { CoreProvider, setCurrentWorkspace } from "@multica/core/platform";
export { WorkspaceSlugProvider } from "@multica/core/paths";
export { useWorkspaceList } from "@multica/core/workspace";
export type { StorageAdapter } from "@multica/core/types/storage";

// One view store per panel: the board's filters and column choices are state the
// fork's pages expect to read through a provider.
export { ViewStoreProvider } from "@multica/core/issues/stores/view-store-context";
export { createIssueViewStore } from "@multica/core/issues/stores/view-store";

// Navigation and chrome.
export { NavigationProvider } from "@multica/views/navigation";
export type { NavigationAdapter } from "@multica/views/navigation";
export { PageChromeProvider } from "@multica/views/layout";
// Locales load per active language through `fork-locales.ts` (M-761): the
// nine-language `RESOURCES` map stays out of the entry chunks.
export { loadLocaleResources } from "./fork-locales";
// The webview keeps the reader's language in its own storage, the way the dsh
// island does: same resolution rule (`pickLocale`), no Multica cookie.
export { pickLocale } from "@multica/core/i18n";
export type { LocaleAdapter } from "@multica/core/i18n";
export { SpacePanelContent } from "@multica/views/layout";
export { spaceForPath } from "@multica/core/paths";
export type { AppSpaceId } from "@multica/core/paths";

// The surfaces slices mount; the overlays every page assumes.
export { IssuesPage, IssueDetailRoute } from "@multica/views/issues/components";
export { InboxPage } from "@multica/views/inbox";
export { DecisionsPage } from "@multica/views/decisions";
export { MyIssuesPage } from "@multica/views/my-issues";
export { AllViewsPage } from "@multica/views/issue-views";

// M-741 slice 2: every other page the web app routes, so each one can be its
// own tab here. Detail pages take the resource id as a prop; the group pages
// take none.
export { ProjectsPage, ProjectDetail } from "@multica/views/projects/components";
export { AutopilotsPage, AutopilotDetailPage } from "@multica/views/autopilots/components";
export {
  RuntimesPage,
  RuntimeDetailPage,
  RuntimeSettingsPage,
} from "@multica/views/runtimes";
export { DocsHomePage, DocHistoryPage, DocPage } from "@multica/views/docs";
export { SkillsPage, SkillDetailPage } from "@multica/views/skills";
export { AgentsPage, AgentDetailPage } from "@multica/views/agents";
export { ChooseRuntimePage } from "@multica/views/agents/choose-runtime-page";
export { ManualCreateAgentPage } from "@multica/views/agents/manual-create-agent-page";
export { AgentCreatedPage } from "@multica/views/agents/agent-created-page";
export { AiBuilderSessionPage } from "@multica/views/agents/ai-builder-session-page";
export { MemberDetailPage } from "@multica/views/members";
export { SquadsPage, SquadDetailPage } from "@multica/views/squads/components";
export { AppsPage, AppDetailPage } from "@multica/views/apps";
export { ChatPage } from "@multica/views/chat";
export { SettingsPage } from "@multica/views/settings";
export { DashboardPage } from "@multica/views/dashboard";
export { AttachmentPreviewPage } from "@multica/views/attachments";
export { ModalRegistry } from "@multica/views/modals/registry";
export { Toaster } from "@multica/ui/components/ui/sonner";
export { ErrorBoundary } from "@multica/ui/components/common/error-boundary";
export { PortalContainerProvider } from "@multica/ui/components/ui/portal-container";
export { SidebarProvider } from "@multica/ui/components/ui/sidebar";
export { HostStorageProvider } from "@multica/ui/components/ui/host-storage";
