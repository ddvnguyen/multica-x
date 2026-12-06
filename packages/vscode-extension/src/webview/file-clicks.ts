import { post } from "./bridge";

/**
 * Clickable file paths inside issue content — the code↔issues half of the
 * slice the link interceptor cannot cover. The interceptor owns `<a href>`
 * clicks (Multica routes and external URLs); a file path in an issue body is
 * not a link — it renders as inline `<code>` or plain text. This installer
 * watches the same `document`-level bubble phase for clicks on `<code>`
 * elements whose text parses as a file reference, and posts `open-file` to
 * the host instead of navigating anywhere.
 *
 * The shape rule mirrors the host's `parseFileRef`: `path/to/file.ts`,
 * `file.ts:42`, `file.ts:42:7`. A generic word (`README`) is not clickable;
 * it needs a slash or a `:line` suffix to count as a path.
 */
export function installFilePathClicks(
  doc: Pick<Document, "addEventListener" | "removeEventListener"> = globalThis.document,
): () => void {
  const onClick = (event: MouseEvent): void => {
    const target = event.target as Element | null;
    const code = target?.closest?.("code");
    if (code === null || code === undefined) return;
    const text = (code.textContent ?? "").trim();
    if (!looksLikeFileRef(text)) return;
    event.stopPropagation();
    event.preventDefault();
    post({ kind: "open-file", path: text });
  };
  doc.addEventListener("click", onClick);
  return () => {
    doc.removeEventListener("click", onClick);
  };
}

/**
 * A conservative file-reference test: an extension plus a slash or a line
 * suffix. `Makefile` alone never matches (no dot, no line), so prose code
 * spans stay inert; `src/host/panels.ts:42` and `packages/foo/Makefile`
 * match.
 */
export function looksLikeFileRef(text: string): boolean {
  const trimmed = text.trim();
  if (trimmed === "" || /\s/.test(trimmed)) return false;
  if (trimmed.length > 260) return false;
  const match = /^(.*?)(?::(\d+)(?::(\d+))?)?$/.exec(trimmed);
  const path = match?.[1] ?? "";
  if (!/\.[A-Za-z0-9]{1,10}$/.test(path)) return false;
  return path.includes("/") || path.includes("\\") || match?.[2] !== undefined;
}
