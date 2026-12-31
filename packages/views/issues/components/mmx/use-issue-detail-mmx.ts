"use client";

import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type RefObject } from "react";
import { uiScaleFactor, useAppearanceStore } from "@multica/core/appearance";
import { useChatStore } from "@multica/core/chat";
import { useFeatureEnabled } from "@multica/core/config";
import { MMX_TIERS_FLAG } from "@multica/core/feature-flags";
import { useThreadTimelineDisplayStore, useTimelineDisplayStore } from "@multica/core/issues/stores";
import type { Issue } from "@multica/core/types";
import { getHostGroupResizeBehavior, useHostStorage } from "@multica/ui/components/ui/host-storage";
import { hasRoomForSidebar, useHasRoomForSidebar } from "@multica/ui/hooks/use-mobile";
import {
  scaleKeyboardForZoom,
  useVisualViewportKeyboard,
} from "../../../chat/components/use-visual-viewport-keyboard";
import { useThreadLanding } from "../../../threads/use-thread-landing";

export { uiScaleFactor, useHostStorage, useThreadLanding };

/**
 * Host storage and panel resize behavior for embedded hosts (e.g. dsh island).
 * Web and desktop retain their default `localStorage` and pixel-sized sidebar
 * behavior.
 */
export function useIssueDetailMmxHost() {
  const hostStorage = useHostStorage();
  const sidebarGroupResizeBehavior = getHostGroupResizeBehavior(hostStorage);
  return { hostStorage, sidebarGroupResizeBehavior };
}

/**
 * Below `lg` the properties pane costs the reading column too much. The saved
 * layout therefore only opens it where there is room; the header toggle still
 * works at every width.
 */
export function getMmxDesktopSidebarInitialOpen(savedSidebarOpen: boolean): boolean {
  return savedSidebarOpen && hasRoomForSidebar();
}

/**
 * Keeps the desktop properties sidebar aligned with viewport width crossings
 * (`lg`) and M-920 Wide dialog transitions without overriding manual toggles.
 */
export function useIssueDetailMmxSidebarSync({
  savedSidebarOpen,
  allowPeekSidebar,
  desktopSidebarOpen,
  sidebarRef,
  toggleDesktopSidebar,
}: {
  savedSidebarOpen: boolean;
  allowPeekSidebar: boolean;
  desktopSidebarOpen: boolean;
  sidebarRef: RefObject<{ isCollapsed: () => boolean } | null>;
  toggleDesktopSidebar: () => void;
}) {
  const roomForSidebar = useHasRoomForSidebar();
  const setDesktopSidebarOpen = useCallback(
    (nextOpen: boolean) => {
      const panel = sidebarRef.current;
      if (!panel) return;
      if (panel.isCollapsed() === nextOpen) toggleDesktopSidebar();
    },
    [sidebarRef, toggleDesktopSidebar],
  );

  // Follow the width: crossing below `lg` closes the pane, coming back into
  // room restores the saved layout. A manual toggle between crossings is left
  // alone — only the crossing itself changes the pane.
  const roomForSidebarRef = useRef(roomForSidebar);
  useEffect(() => {
    if (roomForSidebarRef.current === roomForSidebar) return;
    roomForSidebarRef.current = roomForSidebar;
    const next = roomForSidebar && savedSidebarOpen;
    if (next !== desktopSidebarOpen) setDesktopSidebarOpen(next);
  }, [roomForSidebar, savedSidebarOpen, desktopSidebarOpen, setDesktopSidebarOpen]);

  // M-920: when the dialog flips from Default to Wide, `allowPeekSidebar`
  // becomes true without remounting IssueDetail. Edge-trigger on false -> true
  // only, so a manual collapse in Wide mode is not snapped back open.
  const allowPeekSidebarRef = useRef(allowPeekSidebar);
  useEffect(() => {
    const wasAllowed = allowPeekSidebarRef.current;
    allowPeekSidebarRef.current = allowPeekSidebar;
    if (allowPeekSidebar && !wasAllowed) {
      setDesktopSidebarOpen(true);
    }
  }, [allowPeekSidebar, setDesktopSidebarOpen]);
}

/**
 * Tier-picker props for IssueDetail's locked and editable AssigneePicker
 * mounts, gated on `mmx_tiers` (M-965 S3).
 */
export function useIssueDetailMmxTierProps(issue: Issue | null) {
  const mmxTiersEnabled = useFeatureEnabled(MMX_TIERS_FLAG, true);
  const tierId = mmxTiersEnabled ? (issue?.latest_run?.tier_id ?? undefined) : undefined;
  const tierName = mmxTiersEnabled ? (issue?.latest_run?.tier_name ?? undefined) : undefined;
  const modelOverride = mmxTiersEnabled ? (issue?.latest_run?.model_override ?? undefined) : undefined;
  const runtimeId = mmxTiersEnabled ? (issue?.latest_run?.runtime_id ?? undefined) : undefined;

  const lockedTierProps = useMemo(
    () => (mmxTiersEnabled ? { tierId, tierName, modelOverride, runtimeId } : {}),
    [mmxTiersEnabled, tierId, tierName, modelOverride, runtimeId],
  );
  const assigneeTierProps = useMemo(
    () => ({ tierPick: mmxTiersEnabled, tierId, tierName, modelOverride, runtimeId }),
    [mmxTiersEnabled, tierId, tierName, modelOverride, runtimeId],
  );

  return { mmxTiersEnabled, lockedTierProps, assigneeTierProps };
}

/**
 * Soft-keyboard occlusion and floating chat launcher clearance for sticky
 * composers on mobile/zoomed shells.
 */
export function useIssueDetailMmxKeyboard({
  stickyComposer,
  composerRef,
  scrollContainerEl,
}: {
  stickyComposer: boolean;
  composerRef: RefObject<HTMLDivElement | null>;
  scrollContainerEl: HTMLDivElement | null;
}) {
  const floatingChatEnabled = useChatStore((s) => s.floatingChatEnabled);
  const rawKeyboard = useVisualViewportKeyboard();
  const uiScale = useAppearanceStore((s) => s.uiScale);
  const keyboard = useMemo(
    () => scaleKeyboardForZoom(rawKeyboard, uiScale),
    [rawKeyboard, uiScale],
  );

  const [focusedEditable, setFocusedEditable] = useState<HTMLElement | null>(null);
  useEffect(() => {
    const sync = () => {
      const active = document.activeElement;
      const editable =
        active instanceof HTMLElement &&
        (active.isContentEditable ||
          active.tagName === "TEXTAREA" ||
          active.tagName === "INPUT")
          ? active
          : null;
      setFocusedEditable((prev) => (prev === editable ? prev : editable));
    };
    document.addEventListener("focusin", sync);
    document.addEventListener("focusout", sync);
    sync();
    return () => {
      document.removeEventListener("focusin", sync);
      document.removeEventListener("focusout", sync);
    };
  }, []);

  const focusInComposer = !!focusedEditable && !!composerRef.current?.contains(focusedEditable);
  const pinnedComposerHidden = stickyComposer && keyboard !== null && !focusInComposer;

  // Scroll a reply box that took focus above the keyboard. Runs after the frame
  // that hides the pinned composer, so the measurement reflects the visible layout.
  useEffect(() => {
    if (!keyboard || !rawKeyboard || !focusedEditable) return;
    if (composerRef.current?.contains(focusedEditable)) return;
    const container = scrollContainerEl;
    if (!container) return;
    const frame = requestAnimationFrame(() => {
      const visibleBottom =
        container.getBoundingClientRect().bottom - rawKeyboard.occludedBottom;
      const bottom = focusedEditable.getBoundingClientRect().bottom;
      if (bottom > visibleBottom) {
        container.scrollTop += (bottom - visibleBottom + 12) / uiScaleFactor();
      }
    });
    return () => cancelAnimationFrame(frame);
  }, [keyboard, rawKeyboard, focusedEditable, scrollContainerEl, composerRef]);

  const composerStickyStyle: CSSProperties | undefined =
    stickyComposer && keyboard && focusInComposer
      ? { bottom: `${keyboard.occludedBottom}px` }
      : undefined;

  return {
    floatingChatEnabled,
    pinnedComposerHidden,
    composerStickyStyle,
  };
}

/**
 * Reverses top-level timeline presentation when the user chooses newest-first
 * reading order, and re-anchors the viewport on toggle.
 */
export function useIssueDetailMmxTimelineOrder<T>({
  isThread,
  effectiveTimelineFilter,
  filteredItems,
  scrollContainerEl,
}: {
  isThread: boolean;
  effectiveTimelineFilter: string;
  filteredItems: T[];
  scrollContainerEl: HTMLDivElement | null;
}) {
  const issueTimelineNewestFirst = useTimelineDisplayStore((s) => s.order === "newest-first");
  const threadTimelineNewestFirst = useThreadTimelineDisplayStore((s) => s.order === "newest-first");
  const timelineNewestFirst = isThread ? threadTimelineNewestFirst : issueTimelineNewestFirst;

  const items = useMemo<T[]>(
    () =>
      timelineNewestFirst && effectiveTimelineFilter !== "activity"
        ? [...filteredItems].reverse()
        : filteredItems,
    [filteredItems, timelineNewestFirst, effectiveTimelineFilter],
  );

  // Toggling the reading order re-anchors the viewport on the latest entry:
  // newest-first puts it at the top, oldest-first at the bottom.
  const prevNewestFirstRef = useRef(timelineNewestFirst);
  useEffect(() => {
    if (prevNewestFirstRef.current === timelineNewestFirst) return;
    prevNewestFirstRef.current = timelineNewestFirst;
    const el = scrollContainerEl;
    if (!el || typeof el.scrollTo !== "function") return;
    el.scrollTo({ top: timelineNewestFirst ? 0 : el.scrollHeight, behavior: "auto" });
  }, [timelineNewestFirst, scrollContainerEl]);

  return { timelineNewestFirst, items };
}
