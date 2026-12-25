import { create } from "zustand";
import { createJSONStorage, persist } from "zustand/middleware";
import { defaultStorage } from "../../platform/storage";

/**
 * Reading order of the Threads conversation timeline.
 *
 * Mirrors `useTimelineDisplayStore` but is persisted under its own key so a
 * Threads conversation does not share its reading-order preference with the
 * issue-detail Activity timeline (M-1062, Owner decision: comment order is
 * separate between the two views). Defaults to newest-first, since Threads
 * is a chat-like surface where the latest entry is what matters.
 */
export type ThreadTimelineOrder = "oldest-first" | "newest-first";

interface ThreadTimelineDisplayStore {
  order: ThreadTimelineOrder;
  setOrder: (order: ThreadTimelineOrder) => void;
  toggleOrder: () => void;
}

export const useThreadTimelineDisplayStore = create<ThreadTimelineDisplayStore>()(
  persist(
    (set) => ({
      order: "oldest-first",
      setOrder: (order) => set({ order }),
      toggleOrder: () =>
        set((s) => ({
          order: s.order === "newest-first" ? "oldest-first" : "newest-first",
        })),
    }),
    {
      name: "multica_thread_timeline_display",
      storage: createJSONStorage(() => defaultStorage),
    },
  ),
);
