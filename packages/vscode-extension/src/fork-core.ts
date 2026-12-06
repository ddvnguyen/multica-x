import type { ComponentType, ReactNode } from "react";

/**
 * The always-loaded half of the fork gateway (M-761).
 *
 * Both webview entries import this: providers, stores, navigation and locale
 * plumbing that every surface needs before first paint. Page components live
 * in `fork-pages.ts` behind `React.lazy` so a side bar or a board tab never
 * parses the settings/agents/runtimes graphs; locale data loads per active
 * language through `fork-locales.ts` instead of bundling all nine.
 *
 * `scripts/check-fork-entry.mjs` keeps `@multica/*` inside `fork-*.ts` only.
 */

// Providers and platform state.
export { CoreProvider, setCurrentWorkspace } from "@multica/core/platform";
export { WorkspaceSlugProvider } from "@multica/core/paths";
export { useWorkspaceList } from "@multica/core/workspace";
export type { StorageAdapter } from "@multica/core/types/storage";

// One view store per panel: the board's filters and column choices are state
// the fork's pages expect to read through a provider.
export { ViewStoreProvider } from "@multica/core/issues/stores/view-store-context";
export { createIssueViewStore } from "@multica/core/issues/stores/view-store";

// Navigation and chrome, re-exported from the fork's own modules (M-761).
// `SpacePanelContent` is the sidebar's whole surface; the panel entry never
// imports it, so Rollup tree-shakes the rest of the layout barrel (measured:
// the barrel's unused pages cost ~70 KB, not ~1 MB).
export { NavigationProvider } from "@multica/views/navigation";
export type { NavigationAdapter } from "@multica/views/navigation";
export { PageChromeProvider } from "@multica/views/layout";
export { SpacePanelContent } from "@multica/views/layout";
export { useAppearanceStore } from "@multica/core/appearance";
// The build stamp for the About row: injected by vite as __MMX_BUILD__
// (M-743 slice 4), null on an unstamped local build — same rule as the web.
export { mmxBuild } from "@multica/views/build-info";
export type { MmxBuild } from "@multica/views/build-info";
// The appearance engine: the webviews mount AppearanceSync so fork density
// and mode follow the same device preferences as the web.
export { AppearanceSync } from "@multica/views/common/appearance-sync";
export { spaceForPath } from "@multica/core/paths";
export type { AppSpaceId } from "@multica/core/paths";
// island does: same resolution rule (`pickLocale`), no Multica cookie.
export { pickLocale } from "@multica/core/i18n";
export type { LocaleAdapter, LocaleResources, SupportedLocale } from "@multica/core/i18n";

// Shell overlays every surface mounts.
export { Toaster } from "@multica/ui/components/ui/sonner";
export { ErrorBoundary } from "@multica/ui/components/common/error-boundary";
export { PortalContainerProvider } from "@multica/ui/components/ui/portal-container";
export { SidebarProvider } from "@multica/ui/components/ui/sidebar";
export { HostStorageProvider } from "@multica/ui/components/ui/host-storage";

export type { ComponentType, ReactNode };
