"use client";

import { useEffect, useRef, type RefObject } from "react";
import type { VirtuosoHandle } from "react-virtuoso";
import { defaultStorage } from "@multica/core/platform";

const readKey = (issueId: string) => `mmx.thread-read:${issueId}`;

interface ThreadLanding {
  enabled: boolean;
  issueId: string;
  items: readonly { kind: string; id: string }[];
  newestFirst: boolean;
  /** Timeline loaded and its scroll container mounted. */
  ready: boolean;
  virtuosoRef: RefObject<VirtuosoHandle | null>;
}

/**
 * Opening a Threads conversation lands on the last comment this browser has
 * read, so newer ones follow from there; with nothing newer (or no memory of
 * the thread) it lands on the latest. Once per mount; a comment deep link
 * disables it and keeps its own landing.
 */
export function useThreadLanding({ enabled, issueId, items, newestFirst, ready, virtuosoRef }: ThreadLanding) {
  const landed = useRef(false);
  const messages = items.filter((item) => item.kind !== "activity-group" && item.kind !== "activity-stream");
  const latestId = (newestFirst ? messages[0] : messages[messages.length - 1])?.id;

  // Declared before the writer below: the stored position must be read first.
  useEffect(() => {
    if (!enabled || !ready || landed.current || !latestId) return;
    landed.current = true;
    const lastRead = defaultStorage.getItem(readKey(issueId));
    const found = items.findIndex((item) => item.id === lastRead);
    const caughtUp = found < 0 || lastRead === latestId;
    const index = caughtUp ? (newestFirst ? 0 : items.length - 1) : found;
    // Newer comments sit below the last read one when oldest-first and above
    // it when newest-first, so align to leave them in view.
    const align = caughtUp === newestFirst ? "start" : "end";
    // Estimated row heights settle over a few frames, so re-aim a couple of
    // times. Not cleared on re-run (one-shot), and the ref is null-safe.
    for (const ms of [0, 150, 400]) {
      window.setTimeout(() => virtuosoRef.current?.scrollToIndex({ index, align }), ms);
    }
  }, [enabled, ready, latestId, issueId, items, newestFirst, virtuosoRef]);

  useEffect(() => {
    if (!enabled || !ready || !latestId) return;
    defaultStorage.setItem(readKey(issueId), latestId);
  }, [enabled, ready, latestId, issueId]);
}
