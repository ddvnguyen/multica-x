import { useEffect, useMemo, useState } from "react";
import {
  CoreProvider,
  ErrorBoundary,
  HostStorageProvider,
  ModalRegistry,
  NavigationProvider,
  PageChromeProvider,
  RESOURCES,
  SidebarProvider,
  SpacePanelContent,
  Toaster,
  ViewStoreProvider,
  WorkspaceSlugProvider,
  createIssueViewStore,
  setCurrentWorkspace,
  spaceForPath,
  useWorkspaceList,
} from "../fork";
import type { NavigationAdapter, StorageAdapter } from "../fork";
import type { AppSpaceId } from "../fork";
import type { BootPayload, RouteDescriptor } from "../shared/protocol";
import { parseRoute, routePath } from "../shared/routes";
import { BRIDGE_ORIGIN, BRIDGE_WS, createPanelStorage, onBoot, post } from "./bridge";
import { installImageBridge } from "./image-bridge";

/**
 * The side bar's app: the web's own space panel, not a copy.
 *
 * The host owns the selected area and the active tab's route; this document
 * only renders them. A row click posts `sidebar-open-route` and the host
 * opens or focuses that tab — the side bar never navigates itself. The
 * `pathname` below reports the active tab's route, so every panel highlights
 * the row the tab names, and the panel follows the tab's area.
 */

export type SidebarBoot = BootPayload;

type Area = AppSpaceId;

/** Areas with a shell panel (the plan's header row minus Decisions, which opens a tab). */
function isPanelArea(area: string): area is Area {
  return area === "work" || area === "docs" || area === "team" || area === "autopilots";
}

function bootArea(boot: BootPayload): Area {
  const area = boot.sidebar?.area ?? "work";
  return isPanelArea(area) ? area : "work";
}

/** The area the active tab belongs to, when it has a panel. Decisions opens a tab instead. */
function areaForTab(route: RouteDescriptor | null, slug: string): Area | null {
  if (route === null) return null;
  const space = spaceForPath(routePath(slug === "" ? "w" : slug, route));
  if (space === null || !isPanelArea(space)) return null;
  return space;
}

export function SidebarApp({ initial }: { initial: SidebarBoot }) {
  const [boot, setBoot] = useState(initial);
  useEffect(() => onBoot(setBoot), []);
  const storage = useMemo(() => createPanelStorage(boot.storage), [boot]);

  if (!boot.signedIn) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 p-8 text-center">
        <p className="text-body font-medium text-foreground">Multica is not signed in</p>
        <p className="max-w-sm text-caption text-muted-foreground">
          Run “Multica: Sign In” from the Command Palette and paste a personal access token.
        </p>
      </div>
    );
  }

  return (
    <CoreProvider
      apiBaseUrl={BRIDGE_ORIGIN}
      wsUrl={BRIDGE_WS}
      storage={storage}
      cookieAuth
      identity={{
        platform: "vscode",
        version: boot.version,
        os: detectOs(),
      }}
      locale="en"
      resources={{ en: RESOURCES.en }}
      syncUserLocale={false}
    >
      <SidebarWorkspaceGate boot={boot} storage={storage} />
    </CoreProvider>
  );
}

function detectOs(): string {
  const platform = typeof navigator === "undefined" ? "" : navigator.platform.toLowerCase();
  if (platform.includes("mac")) return "macos";
  if (platform.includes("win")) return "windows";
  if (platform.includes("linux")) return "linux";
  return "unknown";
}

/**
 * Same ordering as the panels' WorkspaceGate: the slug, id and query client
 * settle before the space panel mounts, so the panels address the workspace
 * id the debugger and the badges already use.
 */
function SidebarWorkspaceGate({
  boot,
  storage,
}: {
  boot: SidebarBoot;
  storage: StorageAdapter;
}) {
  const { workspaces, ready } = useWorkspaceList();
  const workspace = useMemo(() => {
    const preferred = boot.workspaceSlug.trim();
    if (preferred === "") return workspaces[0] ?? null;
    return workspaces.find((entry) => entry.slug === preferred) ?? null;
  }, [boot.workspaceSlug, workspaces]);

  useEffect(() => {
    const slug = workspace?.slug;
    const id = workspace?.id;
    if (slug === undefined || id === undefined) return;
    setCurrentWorkspace(slug, id);
    return () => setCurrentWorkspace(null, null);
  }, [workspace]);

  if (!ready) return null;
  if (workspace === null) return null;

  return (
    <WorkspaceSlugProvider slug={workspace.slug}>
      <SidebarSurface boot={boot} storage={storage} slug={workspace.slug} />
    </WorkspaceSlugProvider>
  );
}

function SidebarSurface({
  boot,
  storage,
  slug,
}: {
  boot: SidebarBoot;
  storage: StorageAdapter;
  slug: string;
}) {
  const [area, setArea] = useState<Area>(() => bootArea(boot));
  const [activeRoute, setActiveRoute] = useState<RouteDescriptor | null>(
    () => boot.sidebar?.activeRoute ?? null,
  );
  const [activeSlug, setActiveSlug] = useState(() => boot.sidebar?.activeSlug ?? "");

  useEffect(() => {
    const areaMessage = (event: MessageEvent): void => {
      const data = event.data as
        | { kind: "area"; area: string }
        | { kind: "active-tab"; route: RouteDescriptor | null; slug: string }
        | undefined;
      if (data === undefined || typeof data !== "object") return;
      if (!("kind" in data)) return;
      if (data.kind === "area" && isPanelArea(data.area)) setArea(data.area);
      if (data.kind === "active-tab") {
        setActiveRoute(data.route);
        setActiveSlug(data.slug);
      }
    };
    window.addEventListener("message", areaMessage);
    return () => window.removeEventListener("message", areaMessage);
  }, []);

  const followed = areaForTab(activeRoute, activeSlug === "" ? slug : activeSlug);
  const shown: Area = followed ?? area;

  const activePathname = useMemo(
    () =>
      activeRoute === null
        ? routePath(slug, { view: "board" })
        : routePath(activeSlug === "" ? slug : activeSlug, activeRoute),
    [activeRoute, activeSlug, slug],
  );

  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    if (notice === null) return;
    const timer = setTimeout(() => setNotice(null), 4000);
    return () => clearTimeout(timer);
  }, [notice]);

  const navigation = useMemo<NavigationAdapter>(
    () =>
      createSidebarNavigation({
        slug,
        serverUrl: boot.serverUrl,
        activePathname,
        onUnmapped: (path) => setNotice(`“${labelForUnmapped(path)}” opens in slice 2 — nothing here yet.`),
      }),
    [activePathname, boot.serverUrl, slug],
  );

  const viewStore = useState(() => createIssueViewStore("vscode-sidebar"))[0];

  return (
    <ViewStoreProvider store={viewStore}>
      <HostStorageProvider storage={storage}>
        <NavigationProvider value={navigation}>
          <PageChromeProvider>
            <SidebarProvider storage={storage} className="contents">
              <ErrorBoundary resetKeys={[shown, activePathname]}>
                <div className="flex h-full min-h-0 flex-col bg-app-shell">
                  {notice !== null && (
                    <div className="shrink-0 border-b px-4 py-2 text-caption text-muted-foreground">
                      {notice}
                    </div>
                  )}
                  <SpacePanelContent space={shown} />
                </div>
              </ErrorBoundary>
            </SidebarProvider>
          </PageChromeProvider>
          <ModalRegistry />
          <Toaster />
        </NavigationProvider>
      </HostStorageProvider>
    </ViewStoreProvider>
  );
}

/** A human label for a route the tabs cannot show yet (slice 2 owns it). */
function labelForUnmapped(path: string): string {
  const segment = path.split(/[?#]/)[0]?.split("/").filter(Boolean)[1] ?? "";
  return segment === "" ? "This page" : segment[0]?.toUpperCase() + segment.slice(1);
}

/**
 * The side bar reads the route like a page but never takes one: any
 * navigation opens (or focuses) its tab through the host instead.
 * `pathname` reports the active tab's route so panels highlight the row the
 * tab names; `back`/`forward` are the editor's own.
 */
function createSidebarNavigation(options: {
  slug: string;
  serverUrl: string;
  activePathname: string;
  onUnmapped: (path: string) => void;
}): NavigationAdapter {
  void options.slug;
  const openThroughHost = (path: string): void => {
    const route = parseRoute(path);
    // Slice 2 owns the pages the tabs cannot show yet; the row answers with
    // a visible message, never nothing and never an external browser.
    if (route === null) {
      options.onUnmapped(path);
      return;
    }
    post({ kind: "sidebar-open-route", route });
  };

  return {
    push(path) {
      openThroughHost(path);
    },
    replace(path) {
      openThroughHost(path);
    },
    back() {
      /* The editor owns history; the side bar has none. */
    },
    get pathname() {
      return options.activePathname;
    },
    get searchParams() {
      return new URLSearchParams();
    },
    hash: "",
    // No openInNewTab: AppLink renders the shareable URL in the DOM whenever
    // the adapter defines it, which would turn every row into an external
    // link. Without it the href stays route-relative and every click —
    // left, middle or modifier — runs through push/openThroughHost below.
    getShareableUrl(path) {
      return options.serverUrl === "" ? path : `${options.serverUrl}${path}`;
    },
    canGoBack() {
      return false;
    },
    forward() {
      /* The editor owns history; the side bar has none. */
    },
  };
}

export function installSidebarBridge(): void {
  installImageBridge();
}
