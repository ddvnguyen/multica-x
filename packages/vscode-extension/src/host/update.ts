import { spawn } from "node:child_process";
import * as vscode from "vscode";
import { updateCommand } from "./config";

/**
 * Update the IDE server from inside the IDE.
 *
 * code-server has no in-product updater (it only toasts once a week), and the
 * Owner asked for the reverse: trigger the update from the VS Code web UI and
 * land back in a new build. The command runs the deployment's own updater —
 * `multica.updateCommand`, which swaps the versioned install and restarts the
 * service — detached, because the restart takes this extension host with it.
 */
export async function updateServer(log: vscode.OutputChannel): Promise<void> {
  const command = updateCommand();
  if (command === "") {
    await vscode.window.showWarningMessage(
      "Set multica.updateCommand to the IDE updater script first.",
    );
    return;
  }

  log.appendLine(`update: ${command}`);
  log.show(true);
  const child = spawn(command, {
    shell: true,
    detached: true,
    stdio: ["ignore", "pipe", "pipe"],
  });
  child.stdout?.on("data", (chunk: Buffer) => log.append(chunk.toString()));
  child.stderr?.on("data", (chunk: Buffer) => log.append(chunk.toString()));
  child.on("error", (error) => log.appendLine(`update failed: ${error.message}`));
  child.unref();

  await vscode.window.showInformationMessage(
    "Multica IDE update started. The editor reconnects when the new server is up.",
  );
}
