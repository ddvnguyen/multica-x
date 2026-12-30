/**
 * The bridge between `apply` and the island (M-159).
 *
 * The island never imports dsh: the browser face's `apply` receives the shell
 * context and hands the island a small structural bridge — the same module
 * setter pattern `configureHostRuntime` uses for `createElement`. Nothing set
 * means no shell integration: the header keeps its plain layout and the
 * side-panel toggle does not render at all, so a host without these services
 * keeps applying cleanly.
 */

import type { DshPanelInfo } from "../dsh";
import type {
  SessionsLike,
  SidebarRightLike,
  WorkspacesLike,
} from "./shell-link";

/** What the island may call on the shell's sidebar faces. */
export interface ShellBridge {
  /** The dsh sidebarRight face; absent means the host has no right sidebar. */
  sidebarRight: SidebarRightLike | null;
  /** The dsh workspaces face; absent means folder matching is unavailable. */
  workspaces: WorkspacesLike | null;
  /** The dsh sessions face; absent means session creation is unavailable. */
  sessions: SessionsLike | null;
  /**
   * The shell's panel selection; `null` when the host has no `ctx.layout`.
   * The hosted column reads it to check dsh's hosting gate after naming.
   */
  panelInfo: DshPanelInfo | null;
  /** The host's daemon id, used to filter `local_directory` refs; may be empty. */
  daemonId: string;
  /**
   * The tab kind `Side preview` opens, or `null` when this shell is too old to
   * publish plugin tab types (M-336). The island then previews in its own
   * floating peek, so where `Side preview` lands follows the host and not a
   * guess; the mode itself is offered either way (M-330).
   */
  sidePreviewKind: string | null;
}

let bridge: ShellBridge | null = null;

/** Daemon id from `/multica/config`, which arrives after `apply` bound the bridge. */
let bootDaemonId = "";

/**
 * Hand this module the shell's faces. Called from `apply` exactly once per
 * page; repeated calls replace the bridge, which keeps a hot reload honest.
 */
export function configureHostShell(next: ShellBridge): void {
  bridge =
    next.daemonId === "" && bootDaemonId !== ""
      ? { ...next, daemonId: bootDaemonId }
      : next;
}

/**
 * Publish the host's daemon id once `/multica/config` resolves (S4).
 *
 * `apply` runs before the island knows the host's config, so the bridge starts
 * with an empty id; this fills it in without disturbing the rest of the faces.
 */
export function setHostDaemonId(daemonId: string): void {
  bootDaemonId = daemonId.trim();
  if (bridge !== null) bridge.daemonId = bootDaemonId;
}

/** The bridge `apply` installed, or `null` before it has (tests only). */
export function hostShell(): ShellBridge | null {
  return bridge;
}

/** Drop the bridge. Tests only. */
export function resetHostShell(): void {
  bridge = null;
}
