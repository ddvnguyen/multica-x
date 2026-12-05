import * as vscode from "vscode";
import { BOARD_ROUTE, parseRoute } from "../shared/routes";
import { SECRET_KEY } from "./config";
import { PanelManager } from "./panels";
import { updateServer } from "./update";

/**
 * Multica inside VS Code.
 *
 * The extension is a thin host: it owns the token, the relay and the panel
 * lifecycle. Every pixel comes from `@multica/views`, the same components the
 * web and desktop apps render, so a change to a page reaches all three.
 */

let panels: PanelManager | undefined;

export function activate(context: vscode.ExtensionContext): void {
  const log = vscode.window.createOutputChannel("Multica");
  const manager = new PanelManager(context, log);
  panels = manager;

  context.subscriptions.push(
    log,
    manager,
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (event.affectsConfiguration("multica")) void manager.reload();
    }),
    vscode.commands.registerCommand("multica.openBoard", () =>
      manager.open(BOARD_ROUTE),
    ),
    vscode.commands.registerCommand("multica.openIssue", async () => {
      const value = await vscode.window.showInputBox({
        title: "Open Multica issue",
        prompt: "Issue key or Multica URL",
        placeHolder: "M-719",
        ignoreFocusOut: true,
      });
      if (value === undefined) return;
      const route = issueRoute(value);
      if (route === null) {
        await vscode.window.showErrorMessage(`Not a Multica issue: ${value}`);
        return;
      }
      await manager.open(route);
    }),
    vscode.commands.registerCommand("multica.signIn", async () => {
      const token = await vscode.window.showInputBox({
        title: "Multica personal access token",
        prompt: "Stored in VS Code SecretStorage; never sent to a panel.",
        password: true,
        ignoreFocusOut: true,
      });
      if (token === undefined || token.trim() === "") return;
      await context.secrets.store(SECRET_KEY, token.trim());
      await manager.reload();
      await vscode.window.showInformationMessage("Multica signed in.");
    }),
    vscode.commands.registerCommand("multica.signOut", async () => {
      await context.secrets.delete(SECRET_KEY);
      await manager.reload();
      await vscode.window.showInformationMessage("Multica signed out.");
    }),
    vscode.commands.registerCommand("multica.updateServer", () =>
      updateServer(log),
    ),
  );
}

export function deactivate(): void {
  panels?.dispose();
  panels = undefined;
}

/**
 * Read an issue out of what a person pastes: a bare key, a workspace path, or
 * a full Multica URL. `null` is anything else, which the command refuses rather
 * than opening a panel on a URL it cannot resolve.
 */
function issueRoute(value: string): { view: "issue"; issueId: string } | null {
  const trimmed = value.trim();
  const key = /^([A-Za-z][A-Za-z0-9]*-\d+)$/.exec(trimmed);
  if (key !== null && key[1] !== undefined) {
    return { view: "issue", issueId: key[1] };
  }

  const fromPath = parseRoute(trimmed.includes("://") ? new URL(trimmed).pathname : trimmed);
  return fromPath !== null && fromPath.view === "issue"
    ? { view: "issue", issueId: fromPath.issueId }
    : null;
}
