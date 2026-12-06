import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  AgentDetailPage,
  AttachmentPreviewPage,
  AgentsPage,
  AllViewsPage,
  AppDetailPage,
  AppsPage,
  AutopilotDetailPage,
  AutopilotsPage,
  ChatPage,
  CoreProvider,
  DashboardPage,
  DecisionsPage,
  DocHistoryPage,
  DocPage,
  DocsHomePage,
  ErrorBoundary,
  HostStorageProvider,
  InboxPage,
  IssueDetailRoute,
  IssuesPage,
  MemberDetailPage,
  ModalRegistry,
  MyIssuesPage,
  NavigationProvider,
  PageChromeProvider,
  ProjectDetail,
  ProjectsPage,
  RESOURCES,
  RuntimeDetailPage,
  RuntimeSettingsPage,
  RuntimesPage,
  SettingsPage,
  SidebarProvider,
  SkillDetailPage,
  SkillsPage,
  SquadDetailPage,
  SquadsPage,
  Toaster,
  ViewStoreProvider,
  WorkspaceSlugProvider,
  createIssueViewStore,
  setCurrentWorkspace,
  useWorkspaceList,
} from "../fork";
import type { StorageAdapter } from "../fork";
import type { BootPayload, RouteDescriptor } from "../shared/protocol";
import { panelKey } from "../shared/routes";
import { BRIDGE_ORIGIN, BRIDGE_WS, createPanelStorage, onBoot, post } from "./bridge";
import { createPanelNavigation } from "./navigation";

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

  if (!boot.signedIn) return <SignedOut serverUrl={boot.serverUrl} />;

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
      locale="en"
      resources={{ en: RESOURCES.en }}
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

  return (
    <ViewStoreProvider store={viewStore}>
      <HostStorageProvider storage={storage}>
        <NavigationProvider value={navigation}>
          <PageChromeProvider>
            <SidebarProvider storage={storage} className="contents">
              <ErrorBoundary resetKeys={[panelKey(route)]}>
                <div className="flex h-full min-h-0 flex-col">
                  {route.view === "board" ? (
                    <IssuesPage />
                  ) : route.view === "issue" ? (
                    <IssueDetailRoute routeId={route.issueId} />
                  ) : route.view === "inbox" ? (
                    <InboxPage />
                  ) : route.view === "decisions" ? (
                    <DecisionsPage />
                  ) : route.view === "my-issues" ? (
                    <MyIssuesPage />
                  ) : (
                    <PageRoute path={route.path} />
                  )}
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

/**
 * The page a `page` route names (M-741 slice 2).
 *
 * One case per root in the shared route table, so a side-bar link or an in-app
 * link mounts the web page it points at instead of leaving VS Code. A path the
 * table accepts but this build cannot mount (an attachment preview) says so
 * in place, never a blank tab.
 */
function PageRoute({ path }: { path: string }) {
  const segments = path.split("/").filter((part) => part !== "");
  const root = segments[0] ?? "";
  const id = segments[1] === undefined ? undefined : decodeURIComponent(segments[1]);
  const last = segments[segments.length - 1] ?? "";
  switch (root) {
    case "projects":
      return id === undefined ? <ProjectsPage /> : <ProjectDetail projectId={id} />;
    case "autopilots":
      return id === undefined ? <AutopilotsPage /> : <AutopilotDetailPage autopilotId={id} />;
    case "runtimes": {
      if (id === undefined) return <RuntimesPage />;
      const runtimeId = segments[3];
      if (segments[2] === "runtime" && runtimeId !== undefined) {
        return (
          <RuntimeSettingsPage machineId={id} runtimeId={decodeURIComponent(runtimeId)} />
        );
      }
      return <RuntimeDetailPage runtimeId={id} />;
    }
    case "docs":
      if (id === undefined) return <DocsHomePage />;
      if (last === "history") return <DocHistoryPage docId={id} />;
      return <DocPage docId={id} />;
    case "skills":
      return id === undefined ? <SkillsPage /> : <SkillDetailPage skillId={id} />;
    case "agents":
      return id === undefined ? <AgentsPage /> : <AgentDetailPage agentId={id} />;
    case "members":
      return id === undefined ? <PageUnavailable path={path} /> : <MemberDetailPage userId={id} />;
    case "squads":
      return id === undefined ? <SquadsPage /> : <SquadDetailPage />;
    case "views":
      return <AllViewsPage />;
    case "apps":
      return id === undefined ? <AppsPage /> : <AppDetailPage toolkitSlug={id} />;
    case "chat":
      return <ChatPage />;
    case "settings":
      return <SettingsPage />;
    case "usage":
      return <DashboardPage />;
    case "attachments":
      return id === undefined ? (
        <PageUnavailable path={path} />
      ) : (
        <AttachmentPreviewPage attachmentId={id} />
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
