/**
 * The one module through which this plugin reaches the Multica fork.
 *
 * `scripts/check-fork-entry.mjs` fails the build when any other file under
 * `packages/dsh-plugin/src` imports an `@multica/*` specifier, and it also
 * checks that every specifier here is a public package export. That is the
 * provenance gate: the plugin depends on the fork's published surface, not on
 * whatever a file happens to export, so a refactor of the fork's internals can
 * never silently reach into the island.
 *
 * When the island needs another fork capability, add it here rather than at the
 * call site. Keep the list short: every entry is surface the island must keep
 * working across fork updates.
 */

// Providers and platform state.
export { CoreProvider, setCurrentWorkspace } from "@multica/core/platform";
// The MOCT owner-presence read the rail dots share: one query per workspace,
// reached through the same proxy the heartbeat writer uses.
export { ownerPresenceOptions } from "@multica/core/platform";
export type { OwnerPresenceSnapshot, OwnerPresenceState } from "@multica/core/platform";
export { WorkspaceSlugProvider } from "@multica/core/paths";
export { useCurrentMember } from "@multica/core/permissions";
export { useWorkspaceList } from "@multica/core/workspace";

// The account-level inbox unread summary the rail dot reports on: the same
// options object `InboxPage` reads through `useInboxUnreadCount`, so the dot
// and the page share one cache entry and one request.
export {
  inboxUnreadSummaryEnabled,
  inboxUnreadSummaryOptions,
} from "@multica/core/inbox/queries";
export type { InboxWorkspaceUnread } from "@multica/core/types/inbox";

// Navigation and view state.
export { NavigationProvider } from "@multica/views/navigation";
export { spaceForPath } from "@multica/core/paths";
export type { AppSpaceId } from "@multica/core/paths";
export { IssueOpeningCapabilityProvider } from "@multica/views/issues/issue-opening-capability";
export {
  useTabPresentation,
  ResourceLeadingVisual,
} from "@multica/views/layout";
export type { TabPresentationResult } from "@multica/views/layout";
export { PageChromeProvider } from "@multica/views/layout";
// The upstream side-bar panels (M-846 Slice A): the island renders the same
// panel content the web/desktop shell shows beside the page — Work's Inbox
// sections and project tree, Team's agent groups — instead of a parallel
// strip. `SpacePanelContent` picks the panel by space and renders null for
// spaces without one (Chat, Decisions, Settings), so the island only needs to
// decide whether the active route has a panel, never what it contains.
export { SpacePanelContent } from "@multica/views/layout";
// M-330: the island mounts the same width owner the dashboard does, so its
// list-and-detail pages (Inbox, Chat) get the resize edge and the shared column
// widths the web has. `storage` hands those widths the island's namespaced
// adapter instead of the bare `localStorage` keys, which would collide with the
// shell's own origin.
export { SidebarProvider } from "@multica/ui/components/ui/sidebar";
export type { WidthStorage } from "@multica/ui/components/ui/sidebar";
// M-360: the same store backs the other width owners the pages render — the
// `react-resizable-panels` split layouts and rich-table column widths — so no
// bare key reaches the origin the shell shares.
export { HostStorageProvider } from "@multica/ui/components/ui/host-storage";
export type { NavigationAdapter } from "@multica/views/navigation";
export { ViewStoreProvider } from "@multica/core/issues/stores/view-store-context";
export { createIssueViewStore } from "@multica/core/issues/stores/view-store";
// The pull-based state-restoration channel the island serves its tabs'
// mementos through (M-174): the platform adapter interface the fork's views
// already consume on desktop, so the island mounts the same plumbing rather
// than a rival one.
export { ScrollRestorationProvider } from "@multica/views/platform";
export type { ScrollRestorationAdapter, ScrollRestorationEntry } from "@multica/views/platform";

// The five surfaces the sidebar menu opens, plus their detail depth.
export {
  IssuesPage,
  IssueDetailRoute,
} from "@multica/views/issues/components";
// The side stacks the preview tab renders in dsh's right column (M-336, G6).
// Each is the view's own composition, not a second one.
export { IssueSideStack } from "@multica/views/issues/components";
export { DshSessionOpenerProvider, useDshSessionOpener } from "@multica/views/common/task-transcript";
export { AgentSideStack } from "@multica/views/agents";
export { RuntimeSideStack } from "@multica/views/runtimes";
export { SkillSideStack } from "@multica/views/skills";
export { ProjectSideStack } from "@multica/views/projects/components";
export { AgentsPage, AgentDetailPage } from "@multica/views/agents";
// The agent page's extension point, so a host-supplied section (the MOCT
// Memory tab) rides the fork's own layout instead of a second design.
export type { ExtraAgentSection } from "@multica/views/agents";
export { SkillsPage, SkillDetailPage } from "@multica/views/skills";
export { InboxPage } from "@multica/views/inbox";
// The Threads destination (M-1062, S4): the workspace/project thread page and
// the provider that routes inbox/issue links into it when `mmx_threads` is on.
export { ThreadsPage, ThreadLinksProvider } from "@multica/views/threads";
export { DecisionsPage } from "@multica/views/decisions";
export { decisionsOptions } from "@multica/core/decisions";
export { ChatPage } from "@multica/views/chat";
// The header's other two destinations (M-846 B2): the fork's own Docs and
// Automation pages, mounted at the paths their workspace links already push.
export {
  DocsHomePage,
  DocPage,
  DocHistoryPage,
} from "@multica/views/docs";
export {
  AutopilotsPage,
  AutopilotDetailPage,
} from "@multica/views/autopilots/components";

// Dialogs. The fork's pages ask for a dialog through a module-level store and
// one component renders whatever the store names; the island has no layout that
// mounts it, so it mounts `ModalRegistry` itself (M-146). `useModalStore` is
// here for the other half of that contract: detaching the island has to close
// an open dialog, or the next attach brings it back with the panel.
export { ModalRegistry } from "@multica/views/modals/registry";
export { useModalStore } from "@multica/core/modals";

// The settings page itself, plus the layout it hands a host-supplied group, so
// the MOCT tabs look like every other settings page instead of a second design.
export {
  SettingsPage,
  SettingsCard,
  SettingsRow,
  SettingsSection,
  SettingsTab,
  TierConfigPage,
} from "@multica/views/settings";
export type { ExtraSettingsGroup } from "@multica/views/settings";
export { createMoctGroup, createAgentMemorySections, HIDDEN_SETTINGS_TABS } from "@multica/views/moct";
export type { MoctConnection } from "@multica/views/moct";

// Form primitives the MOCT tabs edit with. Taken from the fork rather than
// styled here so a settings control looks and behaves like the web app's own,
// including the Base UI keyboard and popup behaviour the shell's event handling
// would otherwise have to reproduce.
export { Input } from "@multica/ui/components/ui/input";
export { Switch } from "@multica/ui/components/ui/switch";
export { cn } from "@multica/ui/lib/utils";
export {
  ArrowLeft,
  ArrowRight,
  // `PanelRight*` is the header's side-panel toggle (M-159): the same edge
  // glyph the dsh right sidebar's own control draws.
  PanelRight,
  PanelRightClose,
  ListX,
  Plus,
  RefreshCw,
  Server,
  X,
  Pin,
  PinOff,
  Search,
  FileText,
  Bot,
  Settings,
  MessageSquare,
  ListChecks,
} from "@multica/ui/icons";
export { useScrollFade } from "@multica/ui/hooks/use-scroll-fade";
export { TruncatedTooltip } from "@multica/ui/components/common/truncated-tooltip";
export {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@multica/ui/components/ui/select";

// The workspace's projects as the fork already loads them, and the page-scope
// hook the project's issues route narrows by.
export { usePageScope } from "@multica/views/layout";
export type { PageScope } from "@multica/views/layout";
export { projectListOptions } from "@multica/core/projects/queries";
export { projectResourcesOptions } from "@multica/core/projects";
// Open-worktree (S4): the task workdir target and the issue's task list it is
// resolved from, plus the runtime list that names which daemon ran the task.
export { resolveWorkdirCopyTarget } from "@multica/core/issues";
export { issueTasksOptions } from "@multica/core/issues/queries";
export { runtimeListOptions } from "@multica/core/runtimes";

// The side panel's folder chain (M-316) reads the view: the project route and
// the issue on screen name their project, and the board's filter can name one
// too. These come from the fork's own stores and route resolver, so the header
// reads the same cache entries the page it sits above already fills.
export { useCanonicalIssue } from "@multica/core/issues/canonical-id";
export { useViewStore } from "@multica/core/issues/stores/view-store-context";
// The side preview's body header (M-336) names the issue it shows; the
// workspace pointer is the fork's own page-scope hook, the same one the side
// stack below the header reads.
export { useWorkspaceId } from "@multica/core/hooks";
export type { Project } from "@multica/core/types/project";
export type { ProjectResource } from "@multica/core/types/project";
// The header's workspace switcher (M-1035): the avatar the fork already draws
// for a workspace row, plus the workspace shape the list returns.
export { WorkspaceAvatar } from "@multica/views/workspace/workspace-avatar";
export type { Workspace } from "@multica/core/types";

// Search: reuse the fork's command palette for results instead of a second search.
// NB: v0.8.2 moved the palette's open/toggle store out of `views/search`
// into core, so the island reads it from there and only takes the
// component from the view package.
export { SearchCommand } from "@multica/views/search";
export { useSearchStore } from "@multica/core/command-bar";

// Locale resolution. The island has no cookie and must not write one on dsh's
// origin, so it supplies its own `LocaleAdapter` over `createIslandStorage` and
// resolves it with the fork's own rule instead of a second implementation
// (`client/locale.ts`). Both are DOM-free and server-safe.
export { pickLocale } from "@multica/core/i18n";
export type { LocaleAdapter } from "@multica/core/i18n";

// Shared presentation the island has to own: translations, the error boundary,
// and the portal seat that keeps overlays inside the island's shadow root.
export { RESOURCES } from "@multica/views/locales";
export { ErrorBoundary } from "@multica/ui/components/common/error-boundary";

// Which running MMX turn owns a dsh session (M-136). The snapshot is the same
// workspace-wide key the presence surfaces read, so the composer's takeover
// store costs no request of its own and follows the realtime invalidation the
// task events already trigger.
export { agentTaskSnapshotOptions } from "@multica/core/agents/queries";
export type { AgentTask } from "@multica/core/types";
export { PortalContainerProvider } from "@multica/ui/components/ui/portal-container";

// The runtimes surface (M-174): the same page the desktop and web apps render,
// so the island's Settings can manage what the workspace actually runs on
// instead of only what it stores. The desktop's own wrapper adds daemon state
// its shell owns; a dsh panel has no local daemon, so the props stay unset.
export {
  RuntimesPage,
  RuntimeDetailPage,
  RuntimeSettingsPage,
} from "@multica/views/runtimes";

// The stamped build identity (M-155): one string for one build, injected by
// this package's vite config, so the island's badge, the Settings row and the
// client identity sent to multica-be all read the same value.
export { mmxBuild } from "@multica/views/build-info";

// In-island toasts for ask/plan arrivals (M-362): the fork's sonner surface
// and the realtime + navigation hooks the reporter subscribes through, so the
// island toasts on live `inbox:new` without importing the fork directly.
export { Toaster } from "@multica/ui/components/ui/sonner";
export { useIsCompact } from "@multica/ui/hooks/use-mobile";
export { useWSEvent } from "@multica/core/realtime";
export { useIntentNavigate } from "@multica/views/navigation";
export type { InboxItem } from "@multica/core/types/inbox";
export { toast } from "sonner";

// Appearance: island applies the fork's theme system to its own shadow surface.
export {
  APPEARANCE_STORAGE_KEY,
  APPEARANCE_THEME_ATTR,
  INSTALLED_THEMES_STORAGE_KEY,
  THEME_OPTION_ATTR_PREFIX,
  activeTheme,
  appearanceRootVariables,
  appearanceStylesheet,
  appearanceThemeAttributes,
  appearanceThemeCss,
  selectAppearance,
  useAppearanceStore,
  useInstalledThemesStore,
  useThemeSafeMode,
} from "@multica/core/appearance";
