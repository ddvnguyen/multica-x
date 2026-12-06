import { Suspense, useEffect, useLayoutEffect, useMemo, useState } from "react";
import {
  AppearanceSync,
  CoreProvider,
  ErrorBoundary,
  HostStorageProvider,
  NavigationProvider,
  PageChromeProvider,
  SidebarProvider,
  SpacePanelContent,
  Toaster,
  ViewStoreProvider,
  WorkspaceSlugProvider,
  createIssueViewStore,
  pickLocale,
  setCurrentWorkspace,
  useWorkspaceList,
} from "../fork-core";
import type { NavigationAdapter, StorageAdapter } from "../fork-core";
import type { AppSpaceId, LocaleResources, SupportedLocale } from "../fork-core";
import { ModalRegistry } from "../fork-pages";
import { loadLocaleResources } from "../fork-locales";
import type { BootPayload, RouteDescriptor, SidebarFixedArea } from "../shared/protocol";
import { parseRoute, sidebarActivePath } from "../shared/routes";
import { BRIDGE_ORIGIN, BRIDGE_WS, createPanelStorage, onBoot, post } from "./bridge";
import { installImageBridge } from "./image-bridge";
import { installFilePathClicks } from "./file-clicks";
import { installLinkInterceptor } from "./link-interceptor";
import { createPanelLocaleAdapter } from "./locale";
/**
 * One side bar's app: the web's own space panel for its fixed area, not a copy.
 *
 * The host owns the fixed area and the active tab's route; this document
 * only renders them. A row click posts `sidebar-open-route` and the host
 * opens or focuses that tab — the side bar never navigates itself, and
 * switching tabs never switches the side bar. The `pathname` below reports
 * the active tab's route, so the panel highlights the row the tab names.
 */

export type SidebarBoot = BootPayload;

type Area = SidebarFixedArea;

function bootArea(boot: BootPayload): Area {
  const area = boot.sidebar?.area ?? "work";
  return area === "work" || area === "docs" || area === "team" ? area : "work";
}

export function SidebarApp({ initial }: { initial: SidebarBoot }) {
  const [boot, setBoot] = useState(initial);
  useEffect(() => onBoot(setBoot), []);
  const storage = useMemo(() => createPanelStorage(boot.storage), [boot]);
  // Same adapter as the panels: the space panel mounts shared views, and a
  // view that reads the adapter must not throw in the side bar either.
  const localeAdapter = useMemo(() => createPanelLocaleAdapter(storage), [storage]);
  const locale = useMemo(() => pickLocale(localeAdapter), [localeAdapter]);
  const [resources, setResources] = useState<Record<string, LocaleResources> | null>(null);
  useEffect(() => {
    let live = true;
    // Same gate as the panels: hold first paint until the active language
    // lands, never render against an empty dictionary (M-761 review on #464).
    void loadLocaleResources(locale as SupportedLocale).then((namespaces) => {
      if (live) setResources({ [locale]: namespaces });
    });
    return () => {
      live = false;
    };
  }, [locale]);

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
  if (resources === null) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 p-8 text-center">
        <p className="text-body font-medium text-foreground">Loading…</p>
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
      locale={locale}
      resources={resources}
      localeAdapter={localeAdapter}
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

  const slug = workspace?.slug;
  const id = workspace?.id;
  const [armed, setArmed] = useState<{ slug: string; id: string } | null>(null);
  useLayoutEffect(() => {
    if (slug === undefined || id === undefined) return;
    setCurrentWorkspace(slug, id);
    setArmed({ slug, id });
    return () => setCurrentWorkspace(null, null);
  }, [slug, id]);

  if (!ready) return null;
  if (workspace === null) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 p-8 text-center">
        <p className="text-body font-medium text-foreground">No Multica workspace</p>
        <p className="max-w-sm text-caption text-muted-foreground">
          {boot.workspaceSlug.trim() === ""
            ? "This token can read no workspace."
            : `The configured workspace "${boot.workspaceSlug}" is not readable with this token.`}
        </p>
      </div>
    );
  }
  if (armed === null || armed.slug !== workspace.slug || armed.id !== workspace.id) {
    return null;
  }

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
  // The fixed area comes from the boot payload; the host serves this
  // document only for its own container, so there is nothing to switch.
  const area: Area = bootArea(boot);
  const [activeRoute, setActiveRoute] = useState<RouteDescriptor | null>(
    () => boot.sidebar?.activeRoute ?? null,
  );
  const [activeSlug, setActiveSlug] = useState(() => boot.sidebar?.activeSlug ?? "");

  useEffect(() => {
    const areaMessage = (event: MessageEvent): void => {
      const data = event.data as
        | { kind: "active-tab"; route: RouteDescriptor | null; slug: string }
        | undefined;
      if (data === undefined || typeof data !== "object") return;
      if (!("kind" in data)) return;
      // Highlight only: the panel never follows the tab to another area.
      if (data.kind === "active-tab") {
        setActiveRoute(data.route);
        setActiveSlug(data.slug);
      }
    };
    window.addEventListener("message", areaMessage);
    return () => window.removeEventListener("message", areaMessage);
  }, [slug, storage]);

  const activePath = useMemo(
    () => sidebarActivePath(activeRoute, slug, activeSlug),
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
        activePathname: activePath.pathname,
        activeSearch: activePath.search,
        onUnmapped: (path) =>
          setNotice(`“${labelForUnmapped(path)}” is not available yet.`),
      }),
    [activePath, boot.serverUrl, slug],
  );

  // Same leak as the panels: the host's `did-click-link` fires for row and
  // in-content clicks the side bar already routed through `openThroughHost`
  // above. Stopping propagation here keeps them on `sidebar-open-route`;
  // only untouched external links reach the host's `openExternal` path.
  useEffect(() => {
    const removeLinks = installLinkInterceptor(navigation, boot.serverUrl);
    const removeFiles = installFilePathClicks();
    return () => {
      removeLinks();
      removeFiles();
    };
  }, [navigation, boot.serverUrl]);

  const viewStore = useState(() => createIssueViewStore(`vscode-sidebar-${area}`))[0];

  return (
    <ViewStoreProvider store={viewStore}>
      <AppearanceSync />
      <HostStorageProvider storage={storage}>
        <NavigationProvider value={navigation}>
          <PageChromeProvider>
            <SidebarProvider storage={storage} className="contents">
              <ErrorBoundary resetKeys={[area, activePath.pathname, activePath.search]}>
                <div className="flex h-full min-h-0 flex-col bg-app-shell">
                  {notice !== null && (
                    <div className="shrink-0 border-b px-4 py-2 text-caption text-muted-foreground">
                      {notice}
                    </div>
                  )}
                  <SpacePanelContent space={area as AppSpaceId} />
                </div>
              </ErrorBoundary>
            </SidebarProvider>
          </PageChromeProvider>
          <Suspense fallback={null}>
            <ModalRegistry />
          </Suspense>
          <Toaster />
        </NavigationProvider>
      </HostStorageProvider>
    </ViewStoreProvider>
  );
}

/** A human label for a route the tabs cannot show yet. */
function labelForUnmapped(path: string): string {
  const segment = path.split(/[?#]/)[0]?.split("/").filter(Boolean)[1] ?? "";
  return segment === "" ? "This page" : segment[0]?.toUpperCase() + segment.slice(1);
}

/**
 * The side bar reads the route like a page but never takes one: any
 * navigation opens (or focuses) its tab through the host instead.
 * `pathname` reports the active tab's route so the panel highlights the row
 * the tab names; `back`/`forward` are the editor's own.
 */
function createSidebarNavigation(options: {
  slug: string;
  serverUrl: string;
  activePathname: string;
  activeSearch: string;
  onUnmapped: (path: string) => void;
}): NavigationAdapter {
  void options.slug;
  const openThroughHost = (path: string): void => {
    const route = parseRoute(path);
    // The tabs cannot show this page yet; the row answers with a visible
    // message, never nothing and never an external browser.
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
      return new URLSearchParams(options.activeSearch);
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
