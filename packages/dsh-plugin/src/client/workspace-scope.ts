/**
 * The workspace the island currently speaks as (M-1035).
 *
 * The host config seeds the first visit; once the reader picks a workspace in
 * the header switcher, that choice survives reloads. A stored slug the token
 * can no longer read is ignored by the caller (it falls back to the configured
 * slug or the first readable workspace).
 */

import type { IslandStorage } from "./storage";

/** Storage key of the active workspace slug. */
export const WORKSPACE_SCOPE_KEY = "workspace.v1";

export function readWorkspaceScope(storage: IslandStorage): string | null {
  const stored = storage.getItem(WORKSPACE_SCOPE_KEY);
  return stored === null || stored.trim() === "" ? null : stored.trim();
}

export function writeWorkspaceScope(
  storage: IslandStorage,
  slug: string | null,
): void {
  if (slug === null || slug.trim() === "") {
    storage.removeItem(WORKSPACE_SCOPE_KEY);
    return;
  }
  storage.setItem(WORKSPACE_SCOPE_KEY, slug.trim());
}
