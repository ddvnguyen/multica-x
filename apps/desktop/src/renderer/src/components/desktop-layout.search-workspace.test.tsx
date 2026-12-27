import { useEffect, useState } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { afterAll, afterEach, beforeAll, expect, it, vi } from "vitest";
import { CoreProvider } from "@multica/core/platform";
import { useSearchStore } from "@multica/core/command-bar";
import { useAuthStore } from "@multica/core/auth";
import { workspaceListOptions } from "@multica/core/workspace";
import { RESOURCES } from "@multica/views/locales";
import { useTabStore } from "@multica/core/tabs";
import { getAppRouter } from "@/platform/tab-coordinator";
import { createDesktopLocaleAdapter } from "@/platform/i18n-adapter";
import { DesktopShell } from "./desktop-layout";

const stamp = "2026-11-14T00:00:00Z";
const workspaces = ["a", "b"].map((key) => ({
  id: `workspace-${key}`,
  slug: `synthetic-${key}`,
  name: `Workspace ${key.toUpperCase()}`,
  created_at: stamp,
  updated_at: stamp,
}));
const issue = (key: string) => ({
  id: key === "a" ? "11111111-1111-4111-8111-111111111111" : "22222222-2222-4222-8222-222222222222",
  workspace_id: `workspace-${key}`,
  number: 1,
  identifier: `${key.toUpperCase()}-1`,
  title: `Alpha ${key.toUpperCase()} result`,
  description: null,
  status: "todo",
  priority: "none",
  assignee_type: null,
  assignee_id: null,
  creator_type: "member",
  creator_id: "synthetic-user",
  parent_issue_id: null,
  project_id: null,
  position: 0,
  start_date: null,
  due_date: null,
  metadata: {},
  properties: {},
  created_at: stamp,
  updated_at: stamp,
  match_source: "title",
});
const requests: { path: string; workspace: string }[] = [];
const inboxListeners = new Set<(payload: { slug: string; issueKey: string }) => void>();
const held: { resolve: (response: Response) => void; payload: unknown }[] = [];
// Searches in synthetic-a for this exact query are held. Keyed by query, not
// just by workspace: a search an earlier test aborted (its palette remounted on
// a workspace switch) can still reach this in-process server seconds later,
// once the shared event loop gets to its socket, and must not be counted here.
let holdQuery: string | null = null;
const baseUrl = "http://fixture.local";
let queryClient: QueryClient;
const originalDesktopAPI = window.desktopAPI;
const originalScrollIntoView = Element.prototype.scrollIntoView;
// Retained as an upper bound for a loaded CI runner, not as the primary fix:
// the fixture transport is now in-process (see fetchFixture), so a row no
// longer waits for a loopback request to be dequeued behind the shell's
// startup traffic. CI measured 5-17s API round trips before that change.
const NETWORK_WAIT = { timeout: 15_000 };
const TEST_TIMEOUT = 60_000;

function payloadFor(path: string, workspace: string): unknown {
  if (path === "/api/config") {
    return { feature_flags: {}, allow_signup: false };
  }
  if (path === "/api/me") return {
    id: "synthetic-user", name: "Synthetic user", email: "synthetic@example.test",
    onboarded_at: stamp, onboarding_questionnaire: { source: "other" },
    star_prompt_starred_at: stamp,
  };
  if (path === "/api/workspaces") return workspaces;
  if (path === "/api/issues/search") return { issues: [issue(workspace === "synthetic-b" ? "b" : "a")] };
  if (path === "/api/projects/search" || path === "/api/projects") return { projects: [], total: 0 };
  if (path === "/api/docs/search") return { docs: [] };
  if (path === "/api/docs") return { folders: [], docs: [] };
  if (path === "/api/issues") return { issues: [], total: 0 };
  if (path === "/api/issue-statuses") return { statuses: [] };
  if (path === "/api/autopilots") return { autopilots: [], total: 0 };
  if (path === "/api/agent-run-counts") return {};
  if (path === "/api/issue-view-preferences") return { preferences: [] };
  if (path.endsWith("/members")) return [{
    user_id: "synthetic-user", name: "Synthetic user", email: "synthetic@example.test", role: "owner",
  }];
  // The unsupported local-index endpoint exercises the production HTTP fallback.
  if (path.startsWith("/api/search-index/")) return undefined;
  if (/^\/api\/issues\/[^/]+$/.test(path)) return issue(workspace === "synthetic-b" ? "b" : "a");
  if (path.startsWith("/api/")) return [];
  return undefined;
}

function jsonResponse(payload: unknown): Response {
  return new Response(JSON.stringify(payload ?? { message: "Unsupported synthetic endpoint" }), {
    status: payload === undefined ? 404 : 200,
    headers: { "content-type": "application/json" },
  });
}

// Only the transport is stubbed: the real ApiClient still reads the slug from
// the router and sends X-Workspace-Slug, so these assertions still cover the
// production header path. A loopback server shared this worker's event loop
// with the shell; under CI load its responses were queued for seconds while
// unrelated suites competed for CPU. Promise resolution needs no such queue.
function fetchFixture(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
  const path = new URL(url, baseUrl).pathname;
  const hdrs = new Headers(init?.headers);
  const slugHeader = hdrs.get("x-workspace-slug") ?? "";
  const idHeader = hdrs.get("x-workspace-id") ?? "";
  const workspace = slugHeader || workspaces.find((ws) => ws.id === idHeader)?.slug || "";
  requests.push({ path, workspace });
  const payload = payloadFor(path, workspace);
  if (holdQuery !== null && workspace === "synthetic-a" && path.endsWith("/search")
    && new URL(url, baseUrl).searchParams.get("q") === holdQuery) {
    return new Promise((resolve) => held.push({ resolve, payload }));
  }
  return Promise.resolve(jsonResponse(payload));
}

function ReadyShell() {
  const user = useAuthStore((state) => state.user);
  const { data } = useQuery(workspaceListOptions());
  const [ready, setReady] = useState(false);
  queryClient = useQueryClient();
  useEffect(() => {
    if (!user || !data?.length || ready) return;
    useTabStore.getState().switchWorkspace("synthetic-a", "/synthetic-a/projects");
    setReady(true);
  }, [user, data, ready]);
  return ready ? <DesktopShell /> : null;
}

function input() {
  return screen.getByRole("combobox");
}

async function openSearch() {
  fireEvent.keyDown(document, { key: "k", code: "KeyK", metaKey: true });
  await screen.findByRole("combobox");
}

async function notify(workspace: string) {
  await act(async () => {
    for (const listener of inboxListeners) {
      listener({ slug: workspace, issueKey: workspace === "synthetic-b" ? "B-1" : "A-1" });
    }
  });
  await waitFor(() => expect(getAppRouter().state.location.pathname).toMatch(new RegExp(`^/${workspace}/(inbox|issues/)`)), NETWORK_WAIT);
}

async function mountShell() {
  render(
    <CoreProvider apiBaseUrl={baseUrl} wsUrl={baseUrl.replace("http", "ws") + "/ws"}
      locale="en" resources={RESOURCES} identity={{ platform: "desktop", os: "macos" }}
      localeAdapter={createDesktopLocaleAdapter("en")}>
      <ReadyShell />
    </CoreProvider>,
  );
  await waitFor(() => expect(document.querySelector('[data-slot="app-rail"]')).toBeInTheDocument(), NETWORK_WAIT);
}

beforeAll(() => {
  // cmdk measures selected rows through this browser layout API, absent in jsdom.
  Element.prototype.scrollIntoView = () => {};
  vi.stubGlobal("fetch", fetchFixture);
  localStorage.setItem("multica_token", "synthetic-loopback-token");
  const native = {
    platform: "darwin",
    windowContext: { kind: "main" },
    runtimeConfig: { ok: true, config: { apiUrl: baseUrl, appUrl: baseUrl } },
    getOtherWindowWorkspaces: () => [],
    focusWorkspaceWindow: () => false,
    onInboxOpen: (listener: (payload: { slug: string; issueKey: string }) => void) => {
      inboxListeners.add(listener);
      return () => inboxListeners.delete(listener);
    },
  };
  window.desktopAPI = new Proxy(native, {
    get(target, key) {
      if (key in target) return Reflect.get(target, key);
      if (String(key).startsWith("on")) return () => () => {};
      return () => Promise.resolve(null);
    },
  }) as unknown as Window["desktopAPI"];
});

afterEach(() => {
  cleanup();
  useSearchStore.getState().setOpen(false);
  queryClient?.clear();
  holdQuery = null;
  for (const { resolve, payload } of held.splice(0)) resolve(jsonResponse(payload));
});

afterAll(() => {
  window.desktopAPI = originalDesktopAPI;
  Element.prototype.scrollIntoView = originalScrollIntoView;
  vi.unstubAllGlobals();
});

it("resets completed search rows through a native notification workspace switch", async () => {
  await mountShell();
  await openSearch();
  fireEvent.change(input(), { target: { value: "alpha" } });
  await screen.findByRole("option", { name: /Alpha A result/ }, NETWORK_WAIT);
  await notify("synthetic-b");
  expect(input()).toHaveValue("");
  expect(screen.queryByRole("option", { name: /Alpha A result/ })).not.toBeInTheDocument();
  fireEvent.change(input(), { target: { value: "alpha" } });
  await screen.findByRole("option", { name: /Alpha B result/ }, NETWORK_WAIT);
  expect(requests.some((request) => request.path === "/api/issues/search" && request.workspace === "synthetic-b")).toBe(true);
  fireEvent.keyDown(input(), { key: "ArrowDown" });
  fireEvent.keyDown(input(), { key: "ArrowUp" });
  expect(screen.getByRole("option", { name: /Alpha B result/ })).toHaveAttribute("aria-selected", "true");
  fireEvent.keyDown(input(), { key: "Enter" });
  await waitFor(() => expect(getAppRouter().state.location.pathname).toBe("/synthetic-b/issues/B-1"), NETWORK_WAIT);
}, TEST_TIMEOUT);

it("cancels an in-flight search when the production router switches workspace", async () => {
  await mountShell();
  await openSearch();
  holdQuery = "alpha held";
  fireEvent.change(input(), { target: { value: holdQuery } });
  // Issues, projects and docs: one held search request each. Docs search runs
  // on its own debounce, so waiting for only the first two raced its arrival.
  await waitFor(() => expect(held.length).toBe(3), NETWORK_WAIT);
  await notify("synthetic-b");
  await act(async () => {
    for (const { resolve, payload } of held.splice(0)) resolve(jsonResponse(payload));
  });
  expect(input()).toHaveValue("");
  expect(screen.queryByRole("option", { name: /Alpha A result/ })).not.toBeInTheDocument();
  fireEvent.change(input(), { target: { value: "alpha" } });
  await screen.findByRole("option", { name: /Alpha B result/ }, NETWORK_WAIT);
}, TEST_TIMEOUT);

it("resets a returning workspace while preserving same-workspace search navigation", async () => {
  await mountShell();
  await openSearch();
  fireEvent.change(input(), { target: { value: "alpha" } });
  await screen.findByRole("option", { name: /Alpha A result/ }, NETWORK_WAIT);
  // Notifications within A preserve the query and its results.
  await notify("synthetic-a");
  expect(input()).toHaveValue("alpha");
  expect(screen.getByRole("option", { name: /Alpha A result/ })).toBeInTheDocument();
  await notify("synthetic-b");
  expect(input()).toHaveValue("");
  fireEvent.change(input(), { target: { value: "alpha" } });
  await screen.findByRole("option", { name: /Alpha B result/ }, NETWORK_WAIT);
  await notify("synthetic-a");
  expect(input()).toHaveValue("");
  expect(screen.queryByRole("option", { name: /Alpha B result/ })).not.toBeInTheDocument();
  fireEvent.keyDown(input(), { key: "Escape" });
  await openSearch();
  expect(input()).toHaveValue("");
}, TEST_TIMEOUT);
