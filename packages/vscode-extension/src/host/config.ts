import * as vscode from "vscode";

/**
 * Where the host keeps the two things the panels must never see: the server
 * address and the token.
 *
 * The token lives in `SecretStorage` (code-server persists it since 4.17.1, and
 * VS Code desktop keeps it in the OS keyring). `MULTICA_VSCODE_TOKEN` is the
 * deployment seam for a systemd-managed IDE, where nobody is sitting at a
 * keyring to answer a prompt: the unit reads a 0600 `EnvironmentFile`, and the
 * sign-in command overwrites the secret whenever a person does paste one.
 */

export const SECRET_KEY = "multica.token";
export const STORAGE_KEY = "multica.panel-storage";

export function serverUrl(): string {
  const value = vscode.workspace
    .getConfiguration("multica")
    .get<string>("serverUrl", "")
    .trim();
  return value.replace(/\/+$/, "");
}

export function workspaceSlug(): string {
  return vscode.workspace
    .getConfiguration("multica")
    .get<string>("workspaceSlug", "")
    .trim();
}

export function updateCommand(): string {
  return vscode.workspace
    .getConfiguration("multica")
    .get<string>("updateCommand", "")
    .trim();
}

export async function readToken(
  context: vscode.ExtensionContext,
): Promise<string | null> {
  const stored = await context.secrets.get(SECRET_KEY);
  if (stored !== undefined && stored.trim() !== "") return stored.trim();
  const fromEnv = process.env.MULTICA_VSCODE_TOKEN?.trim();
  return fromEnv !== undefined && fromEnv !== "" ? fromEnv : null;
}

export function readStorage(
  context: vscode.ExtensionContext,
): Record<string, string> {
  return { ...(context.globalState.get<Record<string, string>>(STORAGE_KEY) ?? {}) };
}

/** Persist one preference the panels wrote; the panels stay synchronous. */
export async function writeStorage(
  context: vscode.ExtensionContext,
  key: string,
  value: string | null,
): Promise<void> {
  const stored = readStorage(context);
  if (value === null) {
    if (!(key in stored)) return;
    delete stored[key];
  } else {
    if (stored[key] === value) return;
    stored[key] = value;
  }
  await context.globalState.update(STORAGE_KEY, stored);
}
