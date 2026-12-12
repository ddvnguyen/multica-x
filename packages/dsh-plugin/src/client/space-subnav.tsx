import { createElement as bundledCreateElement, type ReactNode } from "react";
import { cn, type NavigationAdapter } from "../fork";
import {
  FAMILY_ROOTS,
  islandPath,
  type IslandRoute,
} from "./navigation";
import { railSvg, type HostCreateElement, type RailGlyph } from "./seat";
import { familyOfRoute } from "./tabs";

/**
 * The space sub-nav (M-846 B1).
 *
 * The rail is two destinations now — Work and Team — so the families each
 * space owns are listed one level down, in a compact strip under the tab bar.
 * It is navigation only: no new page, no new family, no route the island did
 * not already render. B1 keeps the seven island families; Decisions, Chat and
 * Settings move to the header in B2, so they are deliberately absent here and
 * a restored tab of one of them simply shows no sub-nav.
 *
 * Projects has no family in the island (the board filter in the tab bar is
 * the only project surface), so Work lists the two reachable families and the
 * picks stay inside `ISLAND_FAMILIES`.
 */
export type SpaceId = "work" | "team";

export interface SpaceEntry {
  /** Stable identity for the strip and its tests. */
  id: string;
  label: string;
  glyph: RailGlyph;
  route: IslandRoute;
}

export interface Space {
  id: SpaceId;
  label: string;
  entries: readonly SpaceEntry[];
}

/**
 * Runtimes live under the Settings family (M-349): the device page is a
 * Settings tab, addressed through the query.
 */
export const RUNTIMES_ROUTE: IslandRoute = {
  view: "settings",
  query: "tab=runtimes",
};

export const SPACES: readonly Space[] = [
  {
    id: "work",
    label: "Work",
    entries: [
      { id: "issues", label: "Issues", glyph: "issues", route: FAMILY_ROOTS.issues },
      { id: "inbox", label: "Inbox", glyph: "inbox", route: FAMILY_ROOTS.inbox },
    ],
  },
  {
    id: "team",
    label: "Team",
    entries: [
      { id: "agents", label: "Agents", glyph: "agents", route: FAMILY_ROOTS.agents },
      { id: "skills", label: "Skills", glyph: "skills", route: FAMILY_ROOTS.skills },
      { id: "runtimes", label: "Runtimes", glyph: "settings", route: RUNTIMES_ROUTE },
    ],
  },
];

/** The rail row that owns each space (`MULTICA_ENTRIES`' ids). */
export const SPACE_PANEL_ID: Readonly<Record<SpaceId, string>> = {
  work: "multica",
  team: "multica-team",
};

/**
 * The rail row each island family belongs to (M-846 B1, M-197).
 *
 * Derived from `SPACES` so the shell's highlight and the sub-nav cannot drift:
 * a family listed inside a space selects that space's row, including Settings —
 * Runtimes is a Settings tab, so Settings belongs to Team. Decisions and Chat
 * have no space until B2 puts them in the header, and `selectShellPanel` is a
 * no-op for them, which leaves the rail as the reader left it.
 */
export const PANEL_OF_FAMILY: ReadonlyMap<string, string> = new Map(
  SPACES.flatMap((space) =>
    space.entries.map(
      (entry) => [familyOfRoute(entry.route), SPACE_PANEL_ID[space.id]] as const,
    ),
  ),
);

/** The space a route belongs to; `null` for the B2 header families. */
export function spaceOfRoute(route: IslandRoute): SpaceId | null {
  switch (route.view) {
    case "board":
    case "issue":
    case "inbox":
      return "work";
    case "agents":
    case "agent":
    case "tier-config":
    case "skills":
    case "skill":
    case "settings":
    case "runtime":
    case "runtime-settings":
      return "team";
    case "decisions":
    case "chat":
    case "docs":
    case "doc":
    case "doc-folder":
    case "doc-history":
    case "autopilots":
    case "autopilot":
      return null;
  }
}

/** Whether the strip marks `entry` as the place currently showing. */
export function isSpaceEntryActive(
  entry: SpaceEntry,
  route: IslandRoute,
): boolean {
  switch (entry.id) {
    case "issues":
      return route.view === "board" || route.view === "issue";
    case "inbox":
      return route.view === "inbox";
    case "runtimes":
      return (
        route.view === "runtime" ||
        route.view === "runtime-settings" ||
        (route.view === "settings" &&
          new URLSearchParams(route.query ?? "").get("tab") === "runtimes")
      );
    default:
      return familyOfRoute(route) === entry.id;
  }
}

/**
 * The families of the active space, as buttons on the island's navigation.
 *
 * Element creation goes through the bundled React's `createElement`, like the
 * island around it: the shell only renders the seat, while this strip lives
 * inside the island's own tree.
 */
export function SpaceSubnav({
  slug,
  route,
  navigation,
}: {
  slug: string;
  route: IslandRoute;
  navigation: Pick<NavigationAdapter, "push">;
}) {
  const spaceId = spaceOfRoute(route);
  if (spaceId === null) return null;
  const space = SPACES.find((candidate) => candidate.id === spaceId);
  if (space === undefined) return null;
  const createElement = bundledCreateElement as unknown as HostCreateElement;

  return (
    <nav
      data-space-subnav={space.id}
      aria-label={`Multica ${space.label}`}
      className="flex h-8 shrink-0 items-center gap-1 border-b border-border px-2"
    >
      {space.entries.map((entry) => {
        const active = isSpaceEntryActive(entry, route);
        return (
          <button
            key={entry.id}
            type="button"
            data-subnav-item={entry.id}
            aria-current={active ? "page" : undefined}
            onClick={() => navigation.push(islandPath(slug, entry.route))}
            className={cn(
              "flex h-6 items-center gap-1.5 rounded-md px-2 text-caption transition-colors",
              active
                ? "bg-page-canvas text-foreground ring-1 ring-surface-border"
                : "text-muted-foreground hover:bg-muted/50 hover:text-foreground",
            )}
          >
            {railSvg(createElement, entry.glyph, 14) as ReactNode}
            <span>{entry.label}</span>
          </button>
        );
      })}
    </nav>
  );
}
