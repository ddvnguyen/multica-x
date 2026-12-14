// @vitest-environment jsdom
import { describe, expect, it, beforeEach, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { useIssueOpeningStore } from "@multica/core/issues/stores/issue-opening-store";
import { IssueDialogHost } from "./issue-dialog";
import { useIssueDialogActions } from "../surface/issue-dialog-context";

vi.mock("@multica/core/paths", () => ({
  useWorkspacePaths: () => ({ issueDetail: (_ref: unknown) => "/acme/issues/MUL-1" }),
  issueRouteRef: (issue: unknown) => issue,
}));

vi.mock(
  "../../navigation",
  async (importOriginal: () => Promise<typeof import("../../navigation")>) => {
    const actual = await importOriginal();
    return {
      ...actual,
      AppLink: ({ href, children, ...rest }: any) => (
        <a href={typeof href === "string" ? href : "/acme/issues/MUL-1"} {...rest}>
          {children}
        </a>
      ),
    };
  },
);

vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws-1" }));

vi.mock("@multica/core/issues/canonical-id", () => ({
  useIssueRouteRef: () => ({ id: "issue-1", identifier: "MUL-1" }),
}));

vi.mock("./issue-detail", () => ({
  IssueDetail: ({ issueId, leadingAction, trailingActions }: any) => (
    <div data-testid="issue-detail">
      {issueId}
      {leadingAction}
      {trailingActions}
    </div>
  ),
}));

vi.mock("../../i18n", async () => {
  const actual = await vi.importActual<typeof import("../../i18n")>("../../i18n");
  return {
    ...actual,
    useT: () => ({ t: (fn: (bundle: Record<string, unknown>) => unknown) => fn({
      dialog: {
        title: "Issue", close: "Close", size_wide: "Wide", size_default: "Default width",
      },
      peek: {
        previous: "Previous issue",
        next: "Next issue",
        open_full_page: "Open full page",
        close: "Close preview",
      },
    }) }),
  };
});

function Opener({ issueId }: { issueId: string }) {
  const actions = useIssueDialogActions();
  return <button onClick={() => actions?.open(issueId)}>open</button>;
}

beforeEach(() => {
  useIssueOpeningStore.setState({ dialogSize: "default" });
});

describe("IssueDialogHost", () => {
  it("opens the requested issue and closes on Escape", async () => {
    render(
      <IssueDialogHost>
        <Opener issueId="issue-1" />
      </IssueDialogHost>,
    );
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "open" }));
    expect(await screen.findByRole("dialog")).toBeTruthy();
    expect(screen.getByTestId("issue-detail").textContent).toBe("issue-1");

    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("switches between the default and wide widths", async () => {
    render(
      <IssueDialogHost>
        <Opener issueId="issue-1" />
      </IssueDialogHost>,
    );
    fireEvent.click(screen.getByRole("button", { name: "open" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.getAttribute("data-size")).toBe("default");

    fireEvent.click(screen.getByRole("button", { name: "Wide" }));
    await waitFor(() =>
      expect(screen.getByRole("dialog").getAttribute("data-size")).toBe("wide"),
    );
    expect(useIssueOpeningStore.getState().dialogSize).toBe("wide");

    fireEvent.click(screen.getByRole("button", { name: "Default width" }));
    await waitFor(() =>
      expect(screen.getByRole("dialog").getAttribute("data-size")).toBe("default"),
    );
  });
});
