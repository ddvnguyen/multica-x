import { SEAT_STYLE, applyRailEntryNow, attachIsland, detachIsland, requestRailEntry } from "./island";
import type { IslandRoute } from "./navigation";
import { activeShellPanelId } from "./shell";
import { attachDecisionBadge } from "./decisions-badge-store";
import { attachUnreadBadge } from "./unread-store";

/**
 * The components the dsh shell renders for this plugin.
 *
 * All are hook-free on purpose. The shell calls them through its own
 * `createElement` (the wrapper's host-runtime seam), so they brand elements
 * for the React that renders them and never reach for island hooks across the
 * seat boundary. Element creation is therefore delegated to the shell's own
 * `createElement`.
 */

/** `createElement` from whichever React owns the host tree. */
export type HostCreateElement = (
  type: unknown,
  props?: unknown,
  ...children: unknown[]
) => unknown;

/**
 * The seat the island currently lives in.
 *
 * dsh mounts exactly one `main` cell at a time, so "the seat that was attached
 * last" is "the seat on screen". That is the only node whose removal may
 * detach the island: the shell swaps cells in one commit, and the outgoing
 * seat's ref goes `null` *after* the incoming one has already claimed the
 * island — sweeping every seat that ever existed would tear down the island
 * that just moved.
 */
let activeSeat: HTMLElement | null = null;

/**
 * Ref callback for a seat host.
 *
 * React 18 invokes it with `null` on unmount without saying which node left, and
 * it detaches the ref *before* removing the node from the document — so the
 * sweep runs one microtask later, once the commit that dropped the node has
 * finished. A re-render re-attaches the same node (the ref identity is stable
 * per seat) and leaves it connected, which is what keeps a re-render from
 * detaching a live island.
 */
export function attachSeat(node: HTMLElement | null, route: IslandRoute): void {
  if (node !== null) {
    activeSeat = node;
    attachIsland(node, route);
    return;
  }
  queueMicrotask(() => {
    if (activeSeat !== null && !activeSeat.isConnected) {
      detachIsland();
      activeSeat = null;
    }
  });
}

export interface SeatOptions {
  /** Panel id this seat belongs to; it is the rail row and the `main` key. */
  panelId: string;
  /** The entry this seat opens, and re-opens on every re-attach. */
  route: IslandRoute;
}

/**
 * The main-column seat: an empty element the island owns.
 *
 * One per rail entry, so the element carries the entry it was mounted for and
 * the island opens at that entry rather than at the board every time.
 */
export function createSeatComponent(
  createElement: HostCreateElement,
  seat: SeatOptions,
) {
  // Created once per registration: a stable ref identity is what tells React
  // "same node" across re-renders instead of detach-then-attach.
  const ref = (node: HTMLElement | null): void => attachSeat(node, seat.route);
  return function MulticaSeat() {
    return createElement("div", {
      ref,
      "data-multica-panel": seat.panelId,
      style: SEAT_STYLE,
    });
  };
}

/** The glyphs the rail rows and the space sub-nav draw, sized for a rail. */
export type RailGlyph =
  | "issues"
  | "agents"
  | "skills"
  | "inbox"
  | "decisions"
  | "chat"
  | "settings";

/**
 * The sidebar rail glyph.
 *
 * dsh renders `sidebar.panellist` occupants inside its own button; the icon is
 * geometry only, sized from the owner props, so it inherits the shell's colour
 * and active state. The collapsed rail shows no labels, so the rows are told
 * apart here.
 *
 * The inbox row alone is wrapped in the unread dot's host: a relative box the
 * dot anchors to (the shell renders the row inside `.panelGlyph`, an
 * inline-flex that does not clip) plus the stable ref that keeps the dot
 * painted from `unread-store`. Every other glyph renders exactly as before.
 */
/**
 * The row's click is the only honest signal that the reader picked it.
 *
 * dsh renders this glyph inside its own rail button, so the listener goes on
 * the button (the glyph's `closest`) and covers the label and keyboard
 * activation too. `route` is the entry the row opens; `null` keeps a legacy
 * caller without an entry inert. React 18 renders these components, so no
 * hooks: the listener is a closure made once per row. See `requestRailEntry`.
 */
function createRailIntent(route: IslandRoute | undefined, panelId?: string) {
  let detach: (() => void) | null = null;
  return (node: Element | null): void => {
    detach?.();
    detach = null;
    if (node === null || route === undefined) return;
    const button = node.closest("button");
    if (button === null) return;
    const onClick = () => {
      // When this row is already the shell's active panel, dsh will not mount
      // a new seat for the click; hand the entry to the mounted island now.
      // Otherwise the seat mount it causes consumes the recorded request.
      if (panelId !== undefined && activeShellPanelId() === panelId) {
        if (applyRailEntryNow(route)) return;
      }
      requestRailEntry(route);
    };
    button.addEventListener("click", onClick);
    detach = () => button.removeEventListener("click", onClick);
  };
}

export function createRailIcon(
  createElement: HostCreateElement,
  glyph: RailGlyph,
  route?: IslandRoute,
  panelId?: string,
) {
  if (glyph === "decisions") {
    let detachBadge: (() => void) | null = null;
    const badgeRef = (node: HTMLElement | null) => {
      if (node !== null) {
        detachBadge = attachDecisionBadge(node);
        return;
      }
      detachBadge?.();
      detachBadge = null;
    };
    const intentRef = createRailIntent(route, panelId);
    return function MulticaRailIcon({ size = 16 }: { size?: number }) {
      return createElement(
        "span",
        { ref: intentRef, style: INBOX_GLYPH_HOST_STYLE },
        railSvg(createElement, glyph, size),
        createElement("span", {
          ref: badgeRef,
          "data-multica-decisions-badge": "",
          "aria-hidden": "true",
          style: DECISIONS_BADGE_STYLE,
        }),
      );
    };
  }

  if (glyph !== "inbox") {
    const intentRef = createRailIntent(route, panelId);
    return function MulticaRailIcon({ size = 16 }: { size?: number }) {
      return railSvg(createElement, glyph, size, intentRef);
    };
  }

  // `createRailIcon` runs once per entry, so this ref closure exists once per
  // entry: no per-render allocation, and — like every component this file
  // exports — no hooks. The shell renders these with its React 18, which
  // would find no React 19 dispatcher for a hook.
  let detachDot: (() => void) | null = null;
  const dotHostRef = (node: HTMLElement | null) => {
    if (node !== null) {
      const dot = node.querySelector<HTMLElement>("[data-multica-inbox-dot]");
      detachDot = dot === null ? null : attachUnreadBadge(dot);
      return;
    }
    // React passes null on unmount: detach exactly what this closure attached.
    detachDot?.();
    detachDot = null;
  };
  const intentRef = createRailIntent(route, panelId);
  const rootRef = (node: HTMLElement | null) => {
    dotHostRef(node);
    intentRef(node);
  };

  return function MulticaRailIcon({ size = 16 }: { size?: number }) {
    return createElement(
      "span",
      { ref: rootRef, style: INBOX_GLYPH_HOST_STYLE },
      railSvg(createElement, glyph, size),
      createElement("span", {
        // The hook-free store paints this node's `display` directly.
        "data-multica-inbox-dot": "",
        // Decorative: the row's accessible name is the shell's static
        // aria-label, which the plugin must not mutate.
        "aria-hidden": "true",
        style: INBOX_DOT_STYLE,
      }),
    );
  };
}

/** The glyph box the dot anchors to, inside the shell's `.panelGlyph`. */
const INBOX_GLYPH_HOST_STYLE = {
  position: "relative",
  display: "inline-flex",
} as const;

/**
 * The dot itself. The colour is the shell's own accent token, so the dot
 * follows shell theming; the fallback keeps it visible if the shell ever
 * renames the token.
 */
const INBOX_DOT_STYLE = {
  position: "absolute",
  top: -1,
  right: -1,
  width: 7,
  height: 7,
  borderRadius: 9999,
  background: "var(--dsw-alias-state-business-primary, currentColor)",
} as const;

const DECISIONS_BADGE_STYLE = {
  position: "absolute",
  top: -6,
  right: -8,
  minWidth: 14,
  height: 14,
  padding: "0 3px",
  alignItems: "center",
  justifyContent: "center",
  borderRadius: 9999,
  background: "var(--dsw-alias-state-business-primary, currentColor)",
  color: "var(--dsw-alias-surface-primary, white)",
  fontSize: 9,
  fontWeight: 700,
  lineHeight: "14px",
  fontVariantNumeric: "tabular-nums",
} as const;

/** One glyph's SVG, shared by every rail row. */
export function railSvg(
  createElement: HostCreateElement,
  glyph: RailGlyph,
  size: number,
  ref?: (node: Element | null) => void,
): unknown {
  return createElement(
    "svg",
    {
      ref,
      width: size,
      height: size,
      viewBox: "0 0 24 24",
      fill: "none",
      stroke: "currentColor",
      strokeWidth: 2,
      strokeLinecap: "round",
      strokeLinejoin: "round",
      "aria-hidden": "true",
      focusable: "false",
    },
    ...glyphGeometry(createElement, glyph),
  );
}

function glyphGeometry(
  createElement: HostCreateElement,
  glyph: RailGlyph,
): unknown[] {
  switch (glyph) {
    // Upstream `ListTodo` (packages/ui/icons/glyphs.ts; the issues page icon
    // `routeIconForPath(p.issues())` resolves to in upstream v0.15.0).
    case "issues":
      return [
        createElement("path", { key: "a7qcls", d: "M4 10.5 C4 7.25 4 5.9 4.95 4.95 C5.9 4 7.25 4 10.5 4 L13.5 4 C16.75 4 18.1 4 19.05 4.95 C20 5.9 20 7.25 20 10.5 L20 14.75 C20 18 20 19.35 19.05 20.3 C18.1 21.25 16.75 21.25 13.5 21.25 L10.5 21.25 C7.25 21.25 5.9 21.25 4.95 20.3 C4 19.35 4 18 4 14.75 Z", className: "icon-body" }),
        createElement("path", { key: "h98zly", d: "M8.5 4.1 C8.5 3.3 8.5 2.97 8.73 2.73 C8.97 2.5 9.3 2.5 10.1 2.5 L13.9 2.5 C14.7 2.5 15.03 2.5 15.27 2.73 C15.5 2.97 15.5 3.3 15.5 4.1 L15.5 4.65 C15.5 5.45 15.5 5.78 15.27 6.02 C15.03 6.25 14.7 6.25 13.9 6.25 L10.1 6.25 C9.3 6.25 8.97 6.25 8.73 6.02 C8.5 5.78 8.5 5.45 8.5 4.65 Z", className: "icon-body" }),
        createElement("path", { key: "c3s6r1", d: "M8.75 13.25 L9.94 14.44 C10.47 14.97 10.69 15.19 11 15.19 C11.31 15.19 11.53 14.97 12.06 14.44 L15.25 11.25", className: "icon-cut" }),
      ];
    // Upstream `Users` (packages/ui/icons/glyphs.ts; the team space glyph
    // `AppRail` uses in upstream v0.15.0).
    case "agents":
      return [
        createElement("path", { key: "hb8ula", d: "M6.25 14.5 L4.38 14.5 C3.44 14.5 3.05 14.5 2.77 14.23 C2.5 13.95 2.5 13.56 2.5 12.63 L2.5 8.5 C2.5 6.25 2.5 5.32 3.16 4.66 C3.82 4 4.75 4 7 4 L12.63 4 C13.56 4 13.95 4 14.23 4.27 C14.5 4.55 14.5 4.94 14.5 5.88 L14.5 7.75" }),
        createElement("path", { key: "enze0r", d: "M8.25 14.75 C8.25 12.25 8.25 11.21 8.98 10.48 C9.71 9.75 10.75 9.75 13.25 9.75 L16.5 9.75 C19 9.75 20.04 9.75 20.77 10.48 C21.5 11.21 21.5 12.25 21.5 14.75 L21.5 16 C21.5 18.5 21.5 19.54 20.77 20.27 C20.04 21 19 21 16.5 21 L13.25 21 C10.75 21 9.71 21 8.98 20.27 C8.25 19.54 8.25 18.5 8.25 16 Z", className: "icon-body" }),
        createElement("path", { key: "1xurst", d: "M12.5 14.25v2M17.25 14.25v2", className: "icon-cut" }),
      ];
    case "skills":
      return [
        createElement("path", { key: "1akyts", d: "M12 7v14" }),
        createElement("path", { key: "7q9ll5", d: "M16 12h2" }),
        createElement("path", { key: "msurwy", d: "M16 8h2" }),
        createElement("path", {
          key: "ruj8y",
          d: "M3 18a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h5a4 4 0 0 1 4 4 4 4 0 0 1 4-4h5a1 1 0 0 1 1 1v13a1 1 0 0 1-1 1h-6a3 3 0 0 0-3 3 3 3 0 0 0-3-3z",
        }),
        createElement("path", { key: "32wvfc", d: "M6 12h2" }),
        createElement("path", { key: "30oboj", d: "M6 8h2" }),
      ];
    case "inbox":
      return [
        createElement("polyline", { key: "o97t9d", points: "22 12 16 12 14 15 10 15 8 12 2 12" }),
        createElement("path", {
          key: "oot6mr",
          d: "M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z",
        }),
      ];
    case "decisions":
      return [
        createElement("path", { key: "page", d: "M7 3h7l4 4v14H7z" }),
        createElement("path", { key: "fold", d: "M14 3v5h5" }),
        createElement("path", { key: "line1", d: "M10 12h5" }),
        createElement("path", { key: "line2", d: "M10 16h3" }),
      ];
    case "chat":
      return [
        createElement("path", {
          key: "18887p",
          d: "M22 17a2 2 0 0 1-2 2H6.828a2 2 0 0 0-1.414.586l-2.202 2.202A.71.71 0 0 1 2 21.286V5a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2z",
        }),
      ];
    case "settings":
      return [
        createElement("path", {
          key: "1i5ecw",
          d: "M9.671 4.136a2.34 2.34 0 0 1 4.659 0 2.34 2.34 0 0 0 3.319 1.915 2.34 2.34 0 0 1 2.33 4.033 2.34 2.34 0 0 0 0 3.831 2.34 2.34 0 0 1-2.33 4.033 2.34 2.34 0 0 0-3.319 1.915 2.34 2.34 0 0 1-4.659 0 2.34 2.34 0 0 0-3.32-1.915 2.34 2.34 0 0 1-2.33-4.033 2.34 2.34 0 0 0 0-3.831A2.34 2.34 0 0 1 6.35 6.051a2.34 2.34 0 0 0 3.319-1.915",
        }),
        createElement("circle", { key: "1v7zrd", cx: "12", cy: "12", r: "3" }),
      ];
  }
}
