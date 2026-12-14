"use client";

import { useCommentComposerStore } from "@multica/core/issues/stores";

/**
 * Whether the bottom comment composer is pinned to the scroll viewport.
 *
 * The stored preference (Settings → Preferences) is the answer at every width.
 * It used to be ignored below `md` because a pinned composer sat under the
 * chat launcher and cost a phone ~15% of its viewport; the Owner asked for the
 * pin on phones anyway (Samsung S23), so the pinning now applies everywhere and
 * the phone clearance is handled where the composer is placed: below `md` the
 * pinned composer rides above the launcher (`max-md:above-chat-launcher`) and
 * the page keeps the launcher's corner reserved at the end of the timeline.
 *
 * Both the composer and its host read this, so the pinning and the 40vh height
 * cap that only makes sense while pinned can never disagree.
 */
export function useStickyComposer(): boolean {
  return useCommentComposerStore((s) => s.sticky);
}
