import { Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  AppearanceSync,
  CoreProvider,
  ErrorBoundary,
  HostStorageProvider,
  NavigationProvider,
  PageChromeProvider,
  SidebarProvider,
  Toaster,
  ViewStoreProvider,
  WorkspaceSlugProvider,
  createIssueViewStore,
  pickLocale,
  setCurrentWorkspace,
  useWorkspaceList,
} from "../fork-core";
import type { StorageAdapter } from "../fork-core";
import type { LocaleResources, SupportedLocale } from "../fork-core";
import {
  AgentCreatedPage,
  AgentDetailPage,
  AgentsPage,
  AiBuilderSessionPage,
  AllViewsPage,
  AppDetailPage,
  AppsPage,
  AttachmentPreviewPage,
  AutopilotDetailPage,
  AutopilotsPage,
  ChatPage,
  ChooseRuntimePage,
  DashboardPage,
  DecisionsPage,
  DocHistoryPage,
  DocPage,
  DocsHomePage,
  InboxPage,
  IssueDetailRoute,
  IssuesPage,
  ManualCreateAgentPage,
  MemberDetailPage,
  ModalRegistry,
  MyIssuesPage,
  ProjectDetail,
  ProjectsPage,
  RuntimeDetailPage,
  RuntimeSettingsPage,
  RuntimesPage,
  SettingsPage,
  SkillDetailPage,
  SkillsPage,
  SquadDetailPage,
  SquadsPage,
} from "../fork-pages";
import { loadLocaleResources } from "../fork-locales";
import type { BootPayload, RouteDescriptor } from "../shared/protocol";
import { panelKey } from "../shared/routes";
import { BRIDGE_ORIGIN, BRIDGE_WS, createPanelStorage, onBoot, post } from "./bridge";
import { installFilePathClicks } from "./file-clicks";
import { installLinkInterceptor } from "./link-interceptor";
import { createPanelLocaleAdapter } from "./locale";
import { createPanelNavigation } from "./navigation";
import { pageTarget } from "./page-target";

/**
 * One panel's app.
 *
 * Every panel renders the same bundle and differs only in the route the host
 * handed it: the board panel mounts `IssuesPage`, an issue panel mounts
 * `IssueDetailRoute`. That is the whole difference from the single-SPA design —
 * the Owner asked for VS Code's tabs and split panels, so the tab strip, the
 * history and the "open an issue" gesture are the editor's, not ours.
 */
export function App({ initial }: { initial: BootPayload }) {
  const [boot, setBoot] = useState(initial);
  useEffect(() => onBoot(setBoot), []);
  const storage = useMemo(() => createPanelStorage(boot.storage), [boot]);
  // The language selector in Settings → Preferences reads its adapter; without
  // one the tab threw and rendered as the error boundary (M-741 slice 2
  // review). The choice is stored with the tab's own storage, so it survives a
  // reopen and is shared across panels by the host.
  const localeAdapter = useMemo(() => createPanelLocaleAdapter(storage), [storage]);
  const locale = useMemo(() => pickLocale(localeAdapter), [localeAdapter]);
  const [resources, setResources] = useState<Record<string, LocaleResources> | null>(null);
  useEffect(() => {
    let live = true;
    // The nine-language map stays out of the entry chunk (M-761): load the
    // active language alone and hold the first paint until it lands, so the
    // UI never renders against an empty dictionary (raw-key flash, M-761
    // review on #464).
    void loadLocaleResources(locale as SupportedLocale).then((namespaces) => {
      if (live) setResources({ [locale]: namespaces });
    });
    return () => {
      live = false;
    };
  }, [locale]);

  if (!boot.signedIn) return <SignedOut serverUrl={boot.serverUrl} />;
  if (resources === null) return <Message title="Loading…" />;

  return (
    <CoreProvider
      apiBaseUrl={BRIDGE_ORIGIN}
      wsUrl={BRIDGE_WS}
      storage={storage}
      // The host adds the credential to every request and every upgrade. The
      // document therefore sends nothing, and there is no session cookie for it
      // to renew.
      cookieAuth
      identity={{
        platform: "vscode",
        version: boot.version,
        os: detectOs(),
      }}
      locale={locale}
      resources={resources}
      localeAdapter={localeAdapter}
      // Cross-device sync would write the account's language from a tab that
      // may share no session with the web app; the local choice is enough.
      syncUserLocale={false}
    >
      <WorkspaceGate boot={boot} storage={storage} />
    </CoreProvider>
  );
}

function detectOs(): string {
  const platform =
    typeof navigator === "undefined" ? "" : navigator.platform.toLowerCase();
  if (platform.includes("mac")) return "macos";
  if (platform.includes("win")) return "windows";
  if (platform.includes("linux")) return "linux";
  return "unknown";
}

/**
 * Resolve the workspace before any page mounts.
 *
 * The fork's pages address every query by the workspace id they read from the
 * slug context, and the API stamps `X-Workspace-Slug` from the platform's own
 * pointer. Both have to be set before the first query leaves, which is why this
 * is a layout effect and the pages stay out of the tree for the one render that
 * precedes it — the same ordering the dsh island needed (M-198).
 */
function WorkspaceGate({
  boot,
  storage,
}: {
  boot: BootPayload;
  storage: ReturnType<typeof createPanelStorage>;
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

  if (!ready) return <Message title="Connecting to Multica…" />;
  if (workspace === null) {
    return (
      <Message
        title="No Multica workspace"
        body={
          boot.workspaceSlug.trim() === ""
            ? "This token can read no workspace."
            : `The configured workspace "${boot.workspaceSlug}" is not readable with this token.`
        }
      />
    );
  }
  if (armed === null || armed.slug !== workspace.slug || armed.id !== workspace.id) {
    return <Message title="Connecting to Multica…" />;
  }

  return (
    <WorkspaceSlugProvider slug={workspace.slug}>
      <PanelSurface boot={boot} storage={storage} slug={workspace.slug} />
    </WorkspaceSlugProvider>
  );
}


function PanelSurface({
  boot,
  storage,
  slug,
}: {
  boot: BootPayload;
  storage: StorageAdapter;
  slug: string;
}) {
  const [route, setRoute] = useState<RouteDescriptor>(boot.route);
  const routeRef = useRef(route);
  routeRef.current = route;
  // The host reveals an open tab by posting a fresh `boot` with its new route
  // (second Inbox row, saved view, Settings section). Seeding state once left
  // those reveals showing the old route (M-741 slice 2 review).
  const incoming = boot.route;
  useEffect(() => {
    setRoute(incoming);
  }, [incoming]);

  const viewStore = useState(() => createIssueViewStore("vscode-issues"))[0];
  const navigation = useMemo(
    () =>
      createPanelNavigation({
        slug,
        serverUrl: boot.serverUrl,
        getRoute: () => routeRef.current,
        setRoute,
      }),
    [boot.serverUrl, slug],
  );

  // Shared content (issue and doc descriptions, comments, chat) opens its
  // links by dispatching `multica:navigate` on `window`; without this listener
  // a relative link in an issue did nothing and an absolute Multica URL went
  // to the browser (M-741 slice 2 review). Absolute URLs reach the same event:
  // `getShareableUrl` gives the shared link handler this server's origin.
  useEffect(() => {
    const onNavigate = (event: Event): void => {
      const detail = (event as CustomEvent<{ path?: unknown; disposition?: unknown }>).detail;
      const path = detail?.path;
      if (typeof path !== "string" || path === "") return;
      const disposition = detail.disposition;
      if (disposition === "foreground-tab" || disposition === "background-tab") {
        navigation.openInNewTab?.(path, undefined, {
          activate: disposition === "foreground-tab",
        });
        return;
      }
      navigation.push(path);
    };
    window.addEventListener("multica:navigate", onNavigate);
    return () => window.removeEventListener("multica:navigate", onNavigate);
  }, [navigation]);

  // VS Code's webview preload posts `did-click-link` for every `<a href>`
  // click — even handled ones — which used to leak internal navigation to
  // the browser beside the editor (M-741 slice 2 review). `document` runs
  // after React's root handler and before the host's `window` listener, so
  // stopping propagation here keeps internal links in tabs; only untouched
  // external links reach the host's `openExternal` path.
  useEffect(() => {
    const removeLinks = installLinkInterceptor(navigation, boot.serverUrl);
    const removeFiles = installFilePathClicks();
    return () => {
      removeLinks();
      removeFiles();
    };
  }, [navigation, boot.serverUrl]);

  return (
    <ViewStoreProvider store={viewStore}>
      <AppearanceSync />
      <HostStorageProvider storage={storage}>
        <NavigationProvider value={navigation}>
          <PageChromeProvider>
            <SidebarProvider storage={storage} className="contents">
              <ErrorBoundary resetKeys={[panelKey(route)]}>
                {/* Pages arrive through React.lazy (M-761): the fallback owns
                the tab while the route's own chunk loads, never a blank tab. */}
                <Suspense fallback={<Message title="Loading…" />}>
                  <div className="flex h-full min-h-0 flex-col">
                    {route.view === "board" ? (
                      <IssuesPage />
                    ) : route.view === "issue" ? (
                      <IssueDetailRoute
                        routeId={route.issueId}
                        deliverable={route.deliverable}
                      />
                    ) : route.view === "inbox" ? (
                      <InboxPage />
                    ) : route.view === "decisions" ? (
                      <DecisionsPage />
                    ) : route.view === "my-issues" ? (
                      <MyIssuesPage />
                    ) : (
                      <PageRoute path={route.path} query={route.query} />
                    )}
                  </div>
                </Suspense>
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
/**
 * The page a `page` route names (M-741 slice 2).
 *
 * The decision is `pageTarget`'s (pure, tested); this only maps it to the
 * `@multica/views` element, so a side-bar row or an in-app link mounts the web
 * page it points at instead of leaving VS Code. A path the table accepts but
 * this build cannot mount says so in place, never a blank tab, and a
 * creation/folder path mounts its own page rather than a resource named
 * after the segment.
 */
function PageRoute({ path, query }: { path: string; query?: string }) {
  const target = pageTarget(path);
  const params = new URLSearchParams(query ?? "");
  switch (target.page) {
    case "projects":
      return <ProjectsPage />;
    case "project":
      return <ProjectDetail projectId={target.projectId} />;
    case "autopilots":
      return <AutopilotsPage />;
    case "autopilot":
      return <AutopilotDetailPage autopilotId={target.autopilotId} />;
    case "runtimes":
      return <RuntimesPage />;
    case "runtime":
      return <RuntimeDetailPage runtimeId={target.runtimeId} />;
    case "runtime-settings":
      return <RuntimeSettingsPage machineId={target.machineId} runtimeId={target.runtimeId} />;
    case "docs-home":
      return <DocsHomePage folderId={target.folderId} />;
    case "doc":
      return <DocPage docId={target.docId} />;
    case "doc-history":
      return <DocHistoryPage docId={target.docId} />;
    case "skills":
      return <SkillsPage />;
    case "skill":
      return <SkillDetailPage skillId={target.skillId} />;
    case "agents":
      return <AgentsPage />;
    case "agent":
      return <AgentDetailPage agentId={target.agentId} />;
    case "agent-choose-runtime":
      return <ChooseRuntimePage />;
    case "agent-manual-create":
      return <ManualCreateAgentPage />;
    case "agent-created":
      return <AgentCreatedPage agentId={target.agentId} />;
    case "agent-ai-builder":
      return <AiBuilderSessionPage sessionId={target.sessionId} />;
    case "member":
      return <MemberDetailPage userId={target.userId} />;
    case "squads":
      return <SquadsPage />;
    case "squad":
      return <SquadDetailPage />;
    case "views":
      return <AllViewsPage />;
    case "apps":
      return <AppsPage />;
    case "app":
      return <AppDetailPage toolkitSlug={target.toolkitSlug} />;
    case "chat":
      return <ChatPage />;
    case "settings":
      return <SettingsPage />;
    case "usage":
      return <DashboardPage />;
    case "attachment":
      return (
        <AttachmentPreviewPage
          attachmentId={target.attachmentId}
          filename={params.get("name") ?? undefined}
          initialAddress={params.get("loc") ?? undefined}
        />
      );
    default:
      return <PageUnavailable path={path} />;
  }
}

function PageUnavailable({ path }: { path: string }) {
  return (
    <Message
      title="This page is not in VS Code yet"
      body={`Multica page “${path}” has no VS Code view in this build. Open it in the web app instead.`}
    />
  );
}

function SignedOut({ serverUrl }: { serverUrl: string }) {
  return (
    <Message
      title="Multica is not signed in"
      body={
        serverUrl === ""
          ? "Set multica.serverUrl, then run “Multica: Sign In” from the Command Palette."
          : "Run “Multica: Sign In” from the Command Palette and paste a personal access token."
      }
    >
      <button
        type="button"
        className="mt-2 rounded-md border border-border bg-secondary px-3 py-1.5 text-body text-secondary-foreground hover:bg-secondary/80"
        onClick={() => post({ kind: "sign-in" })}
      >
        Sign in
      </button>
    </Message>
  );
}

function Message({
  title,
  body,
  children,
}: {
  title: string;
  body?: string;
  children?: React.ReactNode;
}) {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-2 p-8 text-center">
      <p className="text-body font-medium text-foreground">{title}</p>
      {body === undefined ? null : (
        <p className="max-w-sm text-caption text-muted-foreground">{body}</p>
      )}
      {children}
    </div>
  );
}
