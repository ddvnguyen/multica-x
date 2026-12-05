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
 *
 * `multica.serverUrl` and `multica.updateCommand` are application-scoped: only
 * the user value or the manifest default counts, and VS Code refuses to let a
 * workspace or folder set them at all. A folder's `.vscode/settings.json` must
 * never redirect the token or choose the shell command the update action runs,
 * so a cloned repository cannot take over the editor.
 *
 * `machine` scope looks like the obvious choice, but code-server runs the
 * extension host remotely: when the workbench rewrites `settings.json` (any
 * preference change, including the colour theme) the machine layer is not
 * re-sent to the host, and `inspect()` drops back to `{ defaultValue: "" }`
 * for the rest of the session. `application` is user-only and still forwarded,
 * so it keeps both properties. `multica.workspaceSlug` stays overridable by
 * design.
 */

export const SECRET_KEY = "multica.token";
export const STORAGE_KEY = "multica.panel-storage";

/** The fields `inspect()` exposes that a user-scoped setting may use. */
export interface InspectedSetting {
  globalValue?: unknown;
  defaultValue?: unknown;
  workspaceValue?: unknown;
  workspaceFolderValue?: unknown;
}

/**
 * Pick the user value. Workspace and workspace-folder values are deliberately
 * ignored: only the user value, or the manifest default, counts.
 */
export function userValue(
  inspected: InspectedSetting | undefined,
  fallback = "",
): string {
  const value = inspected?.globalValue ?? inspected?.defaultValue ?? fallback;
  return typeof value === "string" ? value.trim() : fallback;
}

function setting(key: string): string {
  return userValue(vscode.workspace.getConfiguration("multica").inspect<string>(key));
}

export function serverUrl(): string {
  return setting("serverUrl").replace(/\/+$/, "");
}

export function workspaceSlug(): string {
  return vscode.workspace
    .getConfiguration("multica")
    .get<string>("workspaceSlug", "")
    .trim();
}

export function updateCommand(): string {
  return setting("updateCommand");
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
