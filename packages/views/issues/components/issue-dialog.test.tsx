// @vitest-environment jsdom
import { describe, expect, it, beforeEach, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { useIssueOpeningStore } from "@multica/core/issues/stores/issue-opening-store";
import { IssueDialogHost } from "./issue-dialog";
import { useIssueDialogActions } from "../surface/issue-dialog-context";

vi.mock("./issue-detail", () => ({
  IssueDetail: ({ issueId }: { issueId: string }) => (
    <div data-testid="issue-detail">{issueId}</div>
  ),
}));

vi.mock("../../i18n", async () => {
  const actual = await vi.importActual<typeof import("../../i18n")>("../../i18n");
  return {
    ...actual,
    useT: () => ({ t: (fn: (bundle: Record<string, unknown>) => unknown) => fn({ dialog: {
      title: "Issue", close: "Close", size_wide: "Wide", size_default: "Default width",
    } }) }),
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
