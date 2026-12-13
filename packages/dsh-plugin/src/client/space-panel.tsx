import { SpacePanelContent } from "../fork";
import type { IslandSpace } from "./space";

/**
 * The space panel beside the page (M-909).
 *
 * Earlier the island listed each space's families in a custom strip under the
 * tab bar (`space-subnav.tsx`). The Owner rejected that: the panel has to be
 * the fork's own side bar. This mounts the fork's `SpacePanelContent` — Work,
 * Team, Docs and Autopilots panels, verbatim — in the island's left column, so
 * the rows, sections and empty states are the web app's, not a second design.
 *
 * It is a plain column rather than the fork's `SpacePanel` wrapper: that one
 * reads `useAppShell()`, which the island has no dashboard to provide, and its
 * collapse/peek behaviour belongs to the rail dsh owns. Widths come from the
 * `SidebarProvider` the island already mounts, so the column matches the web
 * card's width and follows a resize made there.
 */
export function IslandSpacePanel({ space }: { space: IslandSpace | null }) {
  if (space === null) return null;
  return (
    <aside
      data-slot="space-panel"
      data-mc="sidebar"
      data-space={space}
      className="relative hidden shrink-0 flex-col overflow-hidden border-r bg-sidebar md:flex w-(--sidebar-width)"
    >
      <div className="flex h-full w-(--sidebar-width) shrink-0 flex-col overflow-hidden">
        <SpacePanelContent space={space} />
      </div>
    </aside>
  );
}
