import * as vscode from "vscode";

/**
 * Open a file path from an issue: `path/to/file.ts`, `file.ts:42`, or
 * `file.ts:42:7`. Relative paths resolve against the first workspace folder.
 * A missing file shows an error instead of opening an empty editor.
 */
export function parseFileRef(ref: string): { path: string; line: number; column: number } | null {
  const trimmed = ref.trim().replace(/^file:\/\//, "");
  if (trimmed === "") return null;
  const match = /^(.*?)(?::(\d+)(?::(\d+))?)?$/.exec(trimmed);
  if (match === null || match[1] === undefined || match[1] === "") return null;
  const line = match[2] === undefined ? 1 : Number.parseInt(match[2], 10);
  const column = match[3] === undefined ? 1 : Number.parseInt(match[3], 10);
  if (!Number.isFinite(line) || line < 1 || !Number.isFinite(column) || column < 1) return null;
  return { path: match[1], line, column };
}

export async function openFilePath(ref?: string, line?: number): Promise<void> {
  const fallback = vscode.window.activeTextEditor?.document.getText(vscode.window.activeTextEditor.selection).trim() ?? "";
  const parsed = parseFileRef(ref ?? fallback);
  if (parsed === null) {
    await vscode.window.showErrorMessage("Select a file path first, e.g. src/host/panels.ts:42.");
    return;
  }
  const folders = vscode.workspace.workspaceFolders;
  const base = folders !== undefined && folders.length > 0 ? folders[0]?.uri.fsPath : undefined;
  const absolute =
    parsed.path.startsWith("/") || /^[A-Za-z]:[\\/]/.test(parsed.path) || base === undefined
      ? parsed.path
      : `${base}/${parsed.path}`;
  const explicitLine = line !== undefined && Number.isFinite(line) && line >= 1 ? Math.floor(line) : parsed.line;
  let document: vscode.TextDocument;
  try {
    document = await vscode.workspace.openTextDocument(vscode.Uri.file(absolute));
  } catch {
    await vscode.window.showErrorMessage(`No file at ${parsed.path}`);
    return;
  }
  const position = new vscode.Position(Math.max(explicitLine - 1, 0), Math.max(parsed.column - 1, 0));
  await vscode.window.showTextDocument(document, {
    selection: new vscode.Range(position, position),
  });
}
