import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { ApiClient } from "@multica/core/api/client";
import { setApiInstance } from "@multica/core/api";
import en from "../../locales/en/inbox.json";
import moctEn from "../../locales/en/moct.json";
import common from "../../locales/en/common.json";

const request = vi.fn();
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("../../i18n", () => ({
  useT: (namespace: string) => {
    const dict = namespace === "inbox" ? en : namespace === "moct" ? moctEn : common;
    return {
      t: (accessor: ((d: unknown) => string) | string, options?: Record<string, unknown>) => {
        if (typeof accessor !== "function") return accessor;
        const value = accessor(dict) as string;
        return options
          ? value.replace(/\{\{(\w+)\}\}/g, (_match, key: string) => String(options[key] ?? ""))
          : value;
      },
    };
  },
  useTimeAgo: () => () => "2 hours ago",
}));

vi.mock("../../navigation", () => ({
  AppLink: ({
    href,
    children,
    ...rest
  }: {
    href: string;
    children: React.ReactNode;
    [key: string]: unknown;
  }) => (
    <a href={href} {...rest}>
      {children}
    </a>
  ),
}));

vi.mock("@multica/core/paths", () => ({
  issueRouteRef: (ref: { id: string }) => ref.id,
  useWorkspacePaths: () => ({
    issueDetail: (ref: string | { id: string }) =>
      `/acme/issues/${typeof ref === "string" ? ref : ref.id}`,
  }),
}));

vi.mock("sonner", () => ({ toast }));

import { OwnerReturnDigest } from "./owner-return-digest";

const DIGEST = {
  wait_cards: [
    {
      id: "wait-1",
      issue_id: "issue-1",
      task_id: "task-1",
      agent_id: "agent-1",
      status: "open",
      timeout_action: "wait",
      questions: [
        {
          prompt: "Which lane?",
          multiple: false,
          options: [{ label: "Web" }, { label: "Mobile" }],
        },
      ],
    },
  ],
  open_plans: [
    {
      id: "plan-1",
      issue_id: "issue-2",
      task_id: "task-2",
      title: "Cutover plan",
      status: "in_review",
      revision: 1,
      sections: [{ sectionId: "s1", heading: "Scope", markdown: "Two lanes." }],
    },
  ],
  auto_default_cards: [
    {
      id: "auto-1",
      issue_id: "issue-3",
      task_id: "task-3",
      agent_id: "agent-1",
      status: "answered",
      timeout_action: "auto_approve",
      answered_by_type: "auto_default",
      answered_at: "2026-12-17T09:00:00Z",
      questions: [
        {
          prompt: "Ship it?",
          multiple: false,
          options: [{ label: "Yes", default: true }, { label: "No" }],
        },
      ],
      answers: [{ selected: [0], text: "" }],
    },
  ],
};

function renderDigest() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <OwnerReturnDigest workspaceId="ws-1" />
    </QueryClientProvider>,
  );
}

function getCalls(pathFragment: string): number {
  return request.mock.calls.filter(([path]) => String(path).includes(pathFragment)).length;
}

beforeEach(() => {
  request.mockReset();
  toast.success.mockReset();
  toast.error.mockReset();
  request.mockResolvedValue(DIGEST);
  setApiInstance({ request } as unknown as ApiClient);
});

describe("OwnerReturnDigest", () => {
  it("fetches the digest on open and renders all three sections", async () => {
    renderDigest();

    expect(request.mock.calls[0]?.[0]).toBe("/api/workspaces/ws-1/owner-return-digest");
    expect(await screen.findByTestId("owner-return-digest")).toBeTruthy();
    expect(
      within(screen.getByTestId("digest-pending-waits")).getByText("Which lane?"),
    ).toBeTruthy();
    expect(
      within(screen.getByTestId("digest-open-plans")).getByText("Cutover plan"),
    ).toBeTruthy();
    const autoCard = within(screen.getByTestId("digest-auto-defaults")).getByTestId(
      "digest-auto-default-card",
    );
    expect(autoCard.textContent).toContain("Ship it?");
    expect(autoCard.textContent).toContain(moctEn.inbox.digest.chosen_answer);
    expect(autoCard.textContent).toContain("Yes");
  });

  it("links wait cards and open plans to their issues, not to the notification", async () => {
    renderDigest();
    await screen.findByTestId("owner-return-digest");

    expect(screen.getByRole("link", { name: "Which lane?" }).getAttribute("href")).toBe(
      "/acme/issues/issue-1",
    );
    expect(screen.getByRole("link", { name: "Cutover plan" }).getAttribute("href")).toBe(
      "/acme/issues/issue-2",
    );
  });

  it("confirms an auto-default card, hides its actions and refreshes the digest", async () => {
    request.mockImplementation((_path: string, init?: RequestInit) =>
      init?.method === "POST" ? Promise.resolve({ card: DIGEST.auto_default_cards[0] }) : Promise.resolve(DIGEST),
    );
    renderDigest();
    const card = await screen.findByTestId("digest-auto-default-card");

    fireEvent.click(within(card).getByTestId("digest-confirm"));

    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "/api/workspaces/ws-1/question-cards/auto-1/confirm-auto-default",
        { method: "POST" },
      ),
    );
    await waitFor(() => expect(within(card).getByText(moctEn.inbox.digest.confirmed)).toBeTruthy());
    expect(within(card).queryByTestId("digest-confirm")).toBeNull();
    expect(within(card).queryByTestId("digest-reopen")).toBeNull();
    await waitFor(() => expect(getCalls("owner-return-digest")).toBeGreaterThanOrEqual(2));
  });

  it("reopens an auto-default card through its own route and refreshes the digest", async () => {
    request.mockImplementation((_path: string, init?: RequestInit) =>
      init?.method === "POST" ? Promise.resolve({ card: DIGEST.auto_default_cards[0] }) : Promise.resolve(DIGEST),
    );
    renderDigest();
    const card = await screen.findByTestId("digest-auto-default-card");

    fireEvent.click(within(card).getByTestId("digest-reopen"));

    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        "/api/workspaces/ws-1/question-cards/auto-1/reopen",
        { method: "POST" },
      ),
    );
    await waitFor(() => expect(within(card).getByText(moctEn.inbox.digest.reopened)).toBeTruthy());
    expect(getCalls("owner-return-digest")).toBeGreaterThanOrEqual(2);
  });

  it("surfaces an action failure and keeps the actions available for a retry", async () => {
    request.mockImplementation((_path: string, init?: RequestInit) =>
      init?.method === "POST" ? Promise.reject(new Error("card changed")) : Promise.resolve(DIGEST),
    );
    renderDigest();
    const card = await screen.findByTestId("digest-auto-default-card");

    fireEvent.click(within(card).getByTestId("digest-confirm"));

    await waitFor(() => expect(within(card).getByRole("alert").textContent).toContain("card changed"));
    expect(within(card).getByTestId("digest-confirm").hasAttribute("disabled")).toBe(false);
  });

  it("offers a retry when the digest read fails", async () => {
    request.mockRejectedValue(new Error("offline"));
    renderDigest();

    expect(await screen.findByTestId("digest-error")).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain(moctEn.inbox.digest.load_failed);
    expect(screen.getByRole("button", { name: moctEn.inbox.digest.retry })).toBeTruthy();
  });

  it("says so when nothing is waiting on the Owner", async () => {
    request.mockResolvedValue({ wait_cards: [], open_plans: [], auto_default_cards: [] });
    renderDigest();

    expect(await screen.findByText(moctEn.inbox.digest.empty)).toBeTruthy();
  });
});
