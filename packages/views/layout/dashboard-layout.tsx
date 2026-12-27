"use client";

import { useMemo, type ReactNode } from "react";
import { useV1LayoutOverride } from "@multica/core/navigation";
import { useCurrentWorkspace } from "@multica/core/paths";
import { ProjectActivityProvider } from "../projects/components/project-chat-activity";
import { SidebarProvider } from "@multica/ui/components/ui/sidebar";
import { cn } from "@multica/ui/lib/utils";
import { WorkspaceTrialNotices } from "../billing/trial-notices";
import { AppearanceSync } from "../common/appearance-sync";
import { ModalRegistry } from "../modals/registry";
import { SourceBackfillModal } from "../onboarding";
import { WindowTitleBarProvider, useWindowTitleBar } from "../platform/window-title-bar";
import { AppRail } from "./app-rail";
import { AppBottomBar } from "./bottom-bar";
import { AppShellProvider } from "./app-shell-context";
import { CompactNavSheet } from "./compact-nav-sheet";
import { DashboardGuard } from "./dashboard-guard";
import { NavigationProgress } from "./navigation-progress";
import { KeptRowsRelease } from "./panels/work-panel";
import { ShellRouteDataPrefetch } from "./route-data-prefetch";
import { SpacePanel } from "./space-panel";
import { V1DocsTreeColumn, useV1DocsTreeVisible } from "./v1-docs-tree-column";
import { V1CompactNavSheet, V1Sidebar } from "./v1-sidebar";
import { WorkspacePresencePrefetch } from "./workspace-presence-prefetch";
import { GlobalShortcuts } from "./global-shortcuts";
import { PreferenceSaveFailureToast } from "./preference-save-failure-toast";

interface DashboardLayoutProps {
  children: ReactNode;
  /** Rendered inside the content column (e.g. ChatWindow, ChatFab — absolute-positioned overlays) */
  extra?: ReactNode;
  /** Loading indicator */
  loadingIndicator?: ReactNode;
  /**
   * A strip above the content card, spanning the section panel and the page
   * (M-413). The web SPA puts its tab strip here so it covers the section menu
   * instead of starting at the card's leading edge; desktop builds its own
   * layout, so nothing renders here unless a host passes it.
   */
  header?: ReactNode;
}

/**
 * The content card: the space panel and the page share one surface on the
 * app shell, split by a single hairline. From `md` up on fine-pointer
 * windows the bottom bar sits under it, in place of a bottom margin; on
 * coarse-pointer touch screens (`>= md`) the bottom bar is hidden so the card
 * restores `mb-2` to match its top and right framing. Below `md` the card is
 * the whole window. Desktop builds the same card in its own layout, under the
 * tab bar.
 */
export function AppShellCard({
  children,
  v1 = false,
}: {
  children: ReactNode;
  v1?: boolean;
}) {
  const docsTreeVisible = useV1DocsTreeVisible();
  const outerTitleBar = useWindowTitleBar();
  const contentTitleBar = useMemo(
    () => (outerTitleBar ? { leadingInset: null } : null),
    [outerTitleBar],
  );
  // Keep a single WindowTitleBarProvider wrapper across v1 <-> classic switches
  // (including when the docked V1 Docs tree mounts/unmounts) so `{children}`
  // never remounts and drops unsaved in-page edits.
  const titleBarValue = v1 && docsTreeVisible ? contentTitleBar : outerTitleBar;

  return (
    <main
      data-mc="page"
      className={cn(
        "relative flex min-h-0 min-w-0 flex-1 flex-row overflow-hidden bg-page-canvas",
        v1
          ? "min-[901px]:mt-2 min-[901px]:mr-2 min-[901px]:mb-2 min-[901px]:rounded-page min-[901px]:shadow-page min-[901px]:ring-hairline min-[901px]:ring-page-border"
          : "md:mt-2 md:mr-2 md:rounded-page md:shadow-page md:ring-hairline md:ring-page-border md:pointer-coarse:mb-2",
      )}
    >
      {v1 ? (
        <>
          <KeptRowsRelease />
          <V1DocsTreeColumn />
        </>
      ) : (
        <SpacePanel />
      )}
      <WindowTitleBarProvider value={titleBarValue}>
        <div className="relative flex min-w-0 flex-1 flex-col overflow-hidden">{children}</div>
      </WindowTitleBarProvider>
    </main>
  );
}

function DashboardShellBody({
  children,
  extra,
  header,
  v1Enabled,
  workspaceV1,
}: {
  children: ReactNode;
  extra?: ReactNode;
  header?: ReactNode;
  v1Enabled: boolean;
  workspaceV1: boolean;
}) {
  return (
    <AppShellProvider v1Enabled={v1Enabled} workspaceV1={workspaceV1}>
      <ShellRouteDataPrefetch>
        <GlobalShortcuts />
        <PreferenceSaveFailureToast />
        <WorkspacePresencePrefetch />
        {v1Enabled ? (
          <>
            <V1Sidebar />
            <V1CompactNavSheet />
          </>
        ) : (
          <>
            <AppRail className="hidden md:flex" />
            <CompactNavSheet />
          </>
        )}
        <div data-ui-scale="" className="flex min-w-0 flex-1 flex-col">
          {header}
          <AppShellCard v1={v1Enabled}>
            <NavigationProgress />
            <WorkspaceTrialNotices />
            {children}
            <ModalRegistry />
            <SourceBackfillModal />
            {extra}
          </AppShellCard>
          {!v1Enabled && <AppBottomBar />}
        </div>
      </ShellRouteDataPrefetch>
    </AppShellProvider>
  );
}

function DashboardShellFrame({
  children,
  extra,
  header,
}: {
  children: ReactNode;
  extra?: ReactNode;
  header?: ReactNode;
}) {
  const { workspaceV1, v1LayoutEnabled: v1Enabled } = useV1LayoutOverride(useCurrentWorkspace());
  return (
    <SidebarProvider
      data-app-shell=""
      compactBreakpoint={v1Enabled ? 901 : undefined}
      className={cn(
        "h-svh bg-page-canvas pt-[env(safe-area-inset-top)] pr-[env(safe-area-inset-right)] pb-[env(safe-area-inset-bottom)] pl-[env(safe-area-inset-left)] [--sidebar-wrapper-fill:var(--page-canvas)]",
        v1Enabled
          ? "min-[901px]:bg-app-shell min-[901px]:[--sidebar-wrapper-fill:var(--app-shell)]"
          : "md:bg-app-shell md:[--sidebar-wrapper-fill:var(--app-shell)]",
      )}
    >
      <ProjectActivityProvider>
        <DashboardShellBody extra={extra} header={header} v1Enabled={v1Enabled} workspaceV1={workspaceV1}>
          {children}
        </DashboardShellBody>
      </ProjectActivityProvider>
    </SidebarProvider>
  );
}

export function DashboardLayout({
  children,
  extra,
  loadingIndicator,
  header,
}: DashboardLayoutProps) {
  return (
    <>
      <AppearanceSync />
      <DashboardGuard
        loadingFallback={
          <div className="flex h-svh items-center justify-center">
            {loadingIndicator}
          </div>
        }
      >
        <DashboardShellFrame extra={extra} header={header}>{children}</DashboardShellFrame>
      </DashboardGuard>
    </>
  );
}
