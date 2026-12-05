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
export { RESOURCES } from "@multica/views/locales";
export { SpacePanelContent } from "@multica/views/layout";
export { spaceForPath } from "@multica/core/paths";
export type { AppSpaceId } from "@multica/core/paths";

// The surfaces slices mount; the overlays every page assumes.
export { IssuesPage, IssueDetailRoute } from "@multica/views/issues/components";
export { InboxPage } from "@multica/views/inbox";
export { DecisionsPage } from "@multica/views/decisions";
export { MyIssuesPage } from "@multica/views/my-issues";
export { ModalRegistry } from "@multica/views/modals/registry";
export { Toaster } from "@multica/ui/components/ui/sonner";
export { ErrorBoundary } from "@multica/ui/components/common/error-boundary";
export { PortalContainerProvider } from "@multica/ui/components/ui/portal-container";
export { SidebarProvider } from "@multica/ui/components/ui/sidebar";
export { HostStorageProvider } from "@multica/ui/components/ui/host-storage";
