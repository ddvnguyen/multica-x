import { spaceForPath, type AppSpaceId } from "../fork";
import { islandPath, type IslandRoute } from "./navigation";

/**
 * Which island routes get the upstream side-bar panel (M-846 Slice A).
 *
 * The rail is two rows — Work and Team — but the panel is the upstream one:
 * the same `SpacePanelContent` the web/desktop shell renders beside the page,
 * chosen by the same rule (`spaceForPath` over the island's own workspace
 * path, so a `/runtimes/...` detail reads as the team space exactly as the
 * web app maps it). Spaces without a panel (Chat, Decisions, Settings) get
 * the page alone; this returns `null` for those.
 *
 * The four spaces mirror upstream `PANEL_SPACES`
 * (`packages/views/layout/app-shell-context.tsx`); `SpacePanelContent` itself
 * returns null for anything else, so this stays a subset check, not a copy
 * of the panel table.
 */
export function panelSpaceForRoute(
  slug: string,
  route: IslandRoute,
): AppSpaceId | null {
  const space = spaceForPath(islandPath(slug, route));
  return space === "work" ||
    space === "team" ||
    space === "docs" ||
    space === "autopilots"
    ? space
    : null;
}

/**
 * The rail row that owns each island family (M-197).
 *
 * The shell highlights the row of the active tab's space, and the rail has
 * only two rows: issues/inbox live under Work, agents/skills/settings under
 * Team (Runtimes is a Settings tab, so Settings belongs to Team). Docs,
 * Autopilots, Decisions and Chat have no row — selecting them is a no-op and
 * the rail stays where the reader left it.
 */
export const PANEL_OF_FAMILY: ReadonlyMap<string, string> = new Map([
  ["issues", "multica"],
  ["inbox", "multica"],
  ["threads", "multica"],
  ["agents", "multica-team"],
  ["skills", "multica-team"],
  ["settings", "multica-team"],
]);
