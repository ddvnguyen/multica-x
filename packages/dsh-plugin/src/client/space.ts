import { FAMILY_ROOTS, type IslandRoute } from "./navigation";
import { familyOfRoute } from "./tabs";

/**
 * Which upstream space a route belongs to (M-909).
 *
 * The island renders the fork's own `SpacePanelContent` beside the page, so a
 * route has to name the space whose panel belongs next to it — the same
 * `AppSpaceId` values `@multica/core/paths` uses. Decisions and Chat are
 * list-and-detail pages that render their own column, so they have no shell
 * panel and return null.
 */
export type IslandSpace = "work" | "docs" | "team" | "autopilots";

/** The space whose list column floats inside its own page, not beside it. */
export function spaceOfRoute(route: IslandRoute): IslandSpace | null {
  switch (route.view) {
    case "board":
    case "issue":
    case "inbox":
      return "work";
    case "docs":
    case "doc":
    case "doc-folder":
    case "doc-history":
      return "docs";
    case "agents":
    case "agent":
    case "tier-config":
    case "skills":
    case "skill":
    case "settings":
    case "runtime":
    case "runtime-settings":
      return "team";
    case "autopilots":
    case "autopilot":
      return "autopilots";
    case "decisions":
    case "chat":
      return null;
  }
}

/** The rail row that owns each space (`MULTICA_ENTRIES`' ids). */
export const SPACE_PANEL_ID: Readonly<Record<"work" | "team", string>> = {
  work: "multica",
  team: "multica-team",
};

/**
 * The rail row each island family belongs to (M-846 B1, M-197).
 *
 * The rail is two rows — Work and Team — and the panel beside the page is the
 * space's, so a family has to select the row of the space it lives in. Derived
 * from the spaces rather than listed by hand so the highlight and the panel
 * cannot drift: Settings belongs to Team (Runtimes is a Settings tab), Docs and
 * Autopilots have no row of their own, and Decisions and Chat have no space, so
 * `selectShellPanel` is a no-op for them and the rail stays as the reader left
 * it.
 */
/** Runtimes live under the Settings family (M-349). */
export const RUNTIMES_ROUTE: IslandRoute = { view: "settings", query: "tab=runtimes" };

const FAMILIES_OF_SPACE: ReadonlyArray<readonly [string, readonly IslandRoute[]]> = [
  [SPACE_PANEL_ID.work, [FAMILY_ROOTS.issues, FAMILY_ROOTS.inbox]],
  [SPACE_PANEL_ID.team, [FAMILY_ROOTS.agents, FAMILY_ROOTS.skills, RUNTIMES_ROUTE]],
];

export const PANEL_OF_FAMILY: ReadonlyMap<string, string> = new Map(
  FAMILIES_OF_SPACE.flatMap(([panelId, routes]) =>
    routes.map((route) => [familyOfRoute(route), panelId] as const),
  ),
);
