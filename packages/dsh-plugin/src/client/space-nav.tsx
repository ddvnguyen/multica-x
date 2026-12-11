"use client";

import type { ReactNode } from "react";
import type { StoreApi } from "zustand/vanilla";
import {
  CheckCircle2,
  FileText,
  Inbox,
  LayoutGrid,
  Settings2,
  Users,
  Zap,
} from "../fork";
import {
  islandPath,
  SPACE_OF_FAMILY,
  SPACE_ROOTS,
  SPACES,
  type IslandFamily,
  type IslandRoute,
  type Space,
} from "./navigation";
import { familyOfRoute, type TabsState } from "./tabs";
import { attachDecisionBadge } from "./decisions-badge-store";
import { attachUnreadBadge } from "./unread-store";

/**
 * The island's header navigation (M-846).
 *
 * The rail keeps two rows — Work and Team — because those are the two places
 * work lives. Everything else the reader needs to move between is here, in the
 * header the island draws once for every view: the five spaces (so Inbox,
 * Decisions and Settings are one click away without a rail row), then the two
 * destinations the island does not render itself (Docs and Automation), which
 * open the Multica web page for this workspace in a new tab.
 *
 * A space button opens that space's root as a tab, the same way a rail row
 * does, so the strip and the header never disagree about what is on screen.
 * The unread dot and the decisions badge live on their own buttons now that
 * the rail has no row for them.
 */
export function SpaceNav({
  slug,
  route,
  tabsStore,
}: {
  slug: string;
  route: IslandRoute;
  tabsStore: StoreApi<TabsState>;
}) {
  const current = SPACE_OF_FAMILY[familyOfRoute(route) as IslandFamily];

  const open = (space: Space) => {
    const url = islandPath(slug, SPACE_ROOTS[space]);
    const id = tabsStore.getState().openTab(url);
    tabsStore.getState().focusTab(id);
  };

  return (
    <nav
      data-space-nav=""
      aria-label="Multica spaces"
      className="flex shrink-0 items-center gap-0.5 self-center"
    >
      {SPACES.map((space) => (
        <SpaceButton
          key={space}
          space={space}
          active={space === current}
          onOpen={() => open(space)}
        />
      ))}
      <span aria-hidden="true" className="mx-1 h-4 w-px shrink-0 bg-border" />
      <ExternalLink
        href={`/multica/${encodeURIComponent(slug)}/docs`}
        label="Docs"
        icon={<FileText className="size-3.5" />}
      />
      <ExternalLink
        href={`/multica/${encodeURIComponent(slug)}/autopilots`}
        label="Automation"
        icon={<Zap className="size-3.5" />}
      />
    </nav>
  );
}

const SPACE_LABELS: Record<Space, string> = {
  work: "Work",
  team: "Team",
  inbox: "Inbox",
  decisions: "Decisions",
  settings: "Settings",
};

function SpaceButton({
  space,
  active,
  onOpen,
}: {
  space: Space;
  active: boolean;
  onOpen: () => void;
}) {
  return (
    <button
      type="button"
      data-space={space}
      data-space-active={active ? "" : undefined}
      aria-current={active ? "page" : undefined}
      onClick={onOpen}
      className={spaceButtonClassName(active)}
    >
      <SpaceIcon space={space} />
      <span className="hidden lg:inline">{SPACE_LABELS[space]}</span>
    </button>
  );
}

function SpaceIcon({ space }: { space: Space }) {
  switch (space) {
    case "work":
      return <LayoutGrid className="size-3.5" />;
    case "team":
      return <Users className="size-3.5" />;
    case "inbox":
      return (
        <span className="relative inline-flex">
          <Inbox className="size-3.5" />
          {/* The rail's dot, moved with the row it belonged to. */}
          <span
            ref={(node) => {
              if (node !== null) attachUnreadBadge(node);
            }}
            data-multica-inbox-dot=""
            aria-hidden="true"
            className="absolute -top-0.5 -right-0.5 hidden size-1.5 rounded-full bg-primary"
          />
        </span>
      );
    case "decisions":
      return (
        <span className="relative inline-flex">
          <CheckCircle2 className="size-3.5" />
          <span
            ref={(node) => {
              if (node !== null) attachDecisionBadge(node);
            }}
            data-multica-decisions-badge=""
            aria-hidden="true"
            className="absolute -top-1 -right-1 hidden rounded-full bg-primary px-1 text-[9px] leading-3 text-primary-foreground"
          />
        </span>
      );
    case "settings":
      return <Settings2 className="size-3.5" />;
  }
}

function ExternalLink({
  href,
  label,
  icon,
}: {
  href: string;
  label: string;
  icon: ReactNode;
}) {
  return (
    <a
      href={href}
      target="_blank"
      rel="noreferrer"
      title={`${label} (opens in a new tab)`}
      className="flex h-7 items-center gap-1.5 rounded-md px-1.5 text-faint-foreground transition-colors hover:bg-muted/50 hover:text-muted-foreground"
    >
      {icon}
      <span className="hidden lg:inline">{label}</span>
    </a>
  );
}

function spaceButtonClassName(active: boolean): string {
  return (
    "flex h-7 items-center gap-1.5 rounded-md px-1.5 transition-colors " +
    (active
      ? "bg-surface-selected font-medium text-surface-selected-foreground"
      : "text-faint-foreground hover:bg-muted/50 hover:text-muted-foreground")
  );
}
