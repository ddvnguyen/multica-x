// @vitest-environment jsdom
import { describe, expect, it, beforeEach, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { useIssueOpeningStore } from "@multica/core/issues/stores/issue-opening-store";
import { IssueDialogHost } from "./issue-dialog";
import { useIssueDialogActions } from "../surface/issue-dialog-context";
import {
  IssuePeekColumnsContext,
  type IssuePeekColumns,
} from "../surface/peek-context";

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
  const moct = (await import("../../locales/en/moct.json")).default;
  const emptyBundle: Record<string, unknown> = {};
  const bundles: Record<string, unknown> = {
    moct,
    issues: {
      peek: {
        previous: "Previous issue",
        next: "Next issue",
        open_full_page: "Open full page",
        close: "Close preview",
      },
    },
  };
  return {
    ...actual,
    useT: (namespace: string) => ({
      t: (fn: (bundle: Record<string, unknown>) => unknown) => fn((bundles[namespace] ?? emptyBundle) as Record<string, unknown>),
    }),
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

const DIALOG_COLUMNS: IssuePeekColumns = [["issue-1", "issue-2", "issue-3"]];

function ColumnsHarness({ issueId }: { issueId: string }) {
  return (
    <IssuePeekColumnsContext.Provider value={DIALOG_COLUMNS}>
      <IssueDialogHost>
        <Opener issueId={issueId} />
      </IssueDialogHost>
    </IssuePeekColumnsContext.Provider>
  );
}

async function openColumnsDialog(issueId = "issue-1") {
  render(<ColumnsHarness issueId={issueId} />);
  fireEvent.click(screen.getByRole("button", { name: "open" }));
  return screen.findByRole("dialog");
}

describe("IssueDialog keyboard with published columns (M-920)", () => {
  it("moves focus into the dialog on open", async () => {
    const dialog = await openColumnsDialog();
    await waitFor(() => expect(document.activeElement).toBe(dialog));
  });

  it("steps J/K through the published order from a target inside the dialog", async () => {
    await openColumnsDialog();
    const detailText = () => screen.getByTestId("issue-detail").textContent ?? "";
    expect(detailText()).toContain("issue-1");

    fireEvent.keyDown(screen.getByRole("dialog"), { key: "j" });
    await waitFor(() => expect(detailText()).toContain("issue-2"));

    fireEvent.keyDown(screen.getByRole("dialog"), { key: "k" });
    await waitFor(() => expect(detailText()).toContain("issue-1"));
  });

  it("closes on Escape from a target inside the dialog", async () => {
    await openColumnsDialog();
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("restores focus to the dialog when navigation unmounts the focused control", async () => {
    await openColumnsDialog();
    // The size toggle unmounts with IssueDetail on navigation (keyed by issueId).
    screen.getByRole("button", { name: "Wide" }).focus();
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Wide");

    fireEvent.keyDown(document.activeElement!, { key: "j" });
    await waitFor(() =>
      expect(screen.getByTestId("issue-detail").textContent).toContain("issue-2"),
    );
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("dialog")));
  });

  it("yields J/K/Escape to nested menus, popovers and modal layers", async () => {
    await openColumnsDialog();
    const detailText = () => screen.getByTestId("issue-detail").textContent ?? "";
    const layers: HTMLElement[] = [];
    const addLayer = (attrs: Record<string, string>) => {
      const layer = document.createElement("div");
      for (const [name, value] of Object.entries(attrs)) layer.setAttribute(name, value);
      const target = document.createElement("button");
      target.textContent = "nested";
      layer.appendChild(target);
      document.body.appendChild(layer);
      layers.push(layer);
      return target;
    };
    try {
      for (const attrs of [
        { role: "menu" },
        { role: "listbox" },
        { "data-slot": "popover-content" },
        { role: "alertdialog" },
      ] as Record<string, string>[]) {
        const target = addLayer(attrs);
        fireEvent.keyDown(target, { key: "j" });
        fireEvent.keyDown(target, { key: "k" });
        fireEvent.keyDown(target, { key: "Escape" });
        expect(detailText()).toContain("issue-1");
        expect(screen.queryByRole("dialog")).not.toBeNull();
      }
      // A modal layer that never moves focus still owns the keys.
      const inert = document.createElement("div");
      inert.setAttribute("data-base-ui-inert", "");
      document.body.appendChild(inert);
      layers.push(inert);
      fireEvent.keyDown(document.body, { key: "j" });
      fireEvent.keyDown(document.body, { key: "Escape" });
      expect(detailText()).toContain("issue-1");
      expect(screen.queryByRole("dialog")).not.toBeNull();
    } finally {
      for (const layer of layers) layer.remove();
    }
    // With the layers gone the dialog owns the keys again.
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "j" });
    await waitFor(() =>
      expect(screen.getByTestId("issue-detail").textContent).toContain("issue-2"),
    );
  });
});
