import { useEffect, useState } from "react";
import {
  Bot,
  FileText,
  ListChecks,
  MessageSquare,
  Settings,
  cn,
  type NavigationAdapter,
} from "../fork";
import {
  getDecisionPendingCount,
  subscribeDecisionPendingCount,
} from "./decisions-badge-store";
import { FAMILY_ROOTS, islandPath, type IslandRoute } from "./navigation";
import { familyOfRoute } from "./tabs";

/**
 * The header's destinations (M-846 B2).
 *
 * The rail is two spaces and the sub-nav lists the families inside each, so the
 * places with no space of their own — Docs, Automation, Settings, Chat — open
 * from the header instead of taking a third rail row. Decisions is here too so
 * its pending badge has a home the reader can see without leaving the page.
 *
 * Icon + tooltip only: the header is a strip, and the label of each button is
 * the page it opens. Settings is the one family also reachable from the Team
 * sub-nav (through Runtimes); both mark it active because both read the same
 * route family.
 */
interface HeaderDestination {
  /** The island family the button opens and marks active. */
  family: "docs" | "autopilots" | "settings" | "chat" | "decisions";
  label: string;
  icon: typeof FileText;
}

export const HEADER_DESTINATIONS: readonly HeaderDestination[] = [
  { family: "docs", label: "Docs", icon: FileText },
  { family: "autopilots", label: "Automation", icon: Bot },
  { family: "settings", label: "Settings", icon: Settings },
  { family: "chat", label: "Chat", icon: MessageSquare },
  { family: "decisions", label: "Decisions", icon: ListChecks },
];

/** The pending Decisions count, kept live by the reporter's store (M-253). */
function useDecisionPendingCount(): number {
  const [count, setCount] = useState(() => getDecisionPendingCount());
  useEffect(() => {
    const sync = () => setCount(getDecisionPendingCount());
    sync();
    return subscribeDecisionPendingCount(sync);
  }, []);
  return count;
}

export function HeaderNav({
  slug,
  route,
  navigation,
}: {
  slug: string;
  route: IslandRoute;
  navigation: Pick<NavigationAdapter, "push">;
}) {
  const pending = useDecisionPendingCount();
  const family = familyOfRoute(route);

  return (
    <nav
      data-header-nav=""
      aria-label="Multica"
      className="flex items-center gap-0.5"
    >
      {HEADER_DESTINATIONS.map((destination) => {
        const active = family === destination.family;
        const Icon = destination.icon;
        const badge =
          destination.family === "decisions" && pending > 0
            ? pending > 99
              ? "99+"
              : String(pending)
            : null;
        return (
          <button
            key={destination.family}
            type="button"
            data-header-nav-item={destination.family}
            aria-label={destination.label}
            aria-current={active ? "page" : undefined}
            title={destination.label}
            onClick={() =>
              navigation.push(islandPath(slug, FAMILY_ROOTS[destination.family]))
            }
            className={cn(
              "relative flex size-7 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted/50 hover:text-foreground",
              active && "bg-page-canvas text-foreground ring-1 ring-surface-border",
            )}
          >
            <Icon className="size-4" aria-hidden />
            {badge === null ? null : (
              <span
                data-header-nav-badge="decisions"
                className="absolute -right-1 -top-1 flex h-3.5 min-w-3.5 items-center justify-center rounded-full bg-primary px-1 text-[9px] font-medium leading-none text-primary-foreground"
              >
                {badge}
              </span>
            )}
          </button>
        );
      })}
    </nav>
  );
}
