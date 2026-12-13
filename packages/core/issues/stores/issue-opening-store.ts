import { create } from "zustand";
import { createJSONStorage, persist } from "zustand/middleware";
import {
  defaultStorage,
  onDefaultStorageAdapterChanged,
} from "../../platform/storage";

/**
 * What a plain click on an issue opens. `dialog` (M-920) is a modal overlay
 * over the current view — no route change, no new tab — and it can also be
 * resized between Default and Wide (see `dialogSize`).
 */
export type IssueOpenMode = "page" | "peek" | "tab" | "dialog";

/** Width of the issue dialog: a compact panel or ~2/3 of the viewport. */
export type IssueDialogSize = "default" | "wide";

interface IssueOpeningState {
  openMode: IssueOpenMode;
  hasUserChoice: boolean;
  dialogSize: IssueDialogSize;
  setOpenMode: (openMode: IssueOpenMode) => void;
  setDefaultOpenMode: (openMode: IssueOpenMode) => void;
  setDialogSize: (size: IssueDialogSize) => void;
}

// Like theme and comment-composer preferences, this personal navigation habit
// is saved on this device across workspaces. Existing users keep full pages.
export const useIssueOpeningStore = create<IssueOpeningState>()(
  persist(
    (set) => ({
      openMode: "page",
      hasUserChoice: false,
      dialogSize: "default",
      setOpenMode: (openMode) => set({ openMode, hasUserChoice: true }),
      setDefaultOpenMode: (openMode) => set({ openMode }),
      setDialogSize: (dialogSize) => set({ dialogSize }),
    }),
    {
      name: "multica_issue_opening",
      storage: createJSONStorage(() => defaultStorage),
      partialize: ({ openMode, dialogSize }) => ({ openMode, dialogSize }),
      merge: (persisted, current) => {
        const stored = persisted && typeof persisted === "object" ? persisted as {
          openMode?: unknown;
          dialogSize?: unknown;
        } : null;
        const mode = stored?.openMode;
        return {
          ...current,
          openMode: mode === "page" || mode === "peek" || mode === "tab" || mode === "dialog"
            ? mode
            : "page",
          hasUserChoice: mode === "page" || mode === "peek" || mode === "tab" || mode === "dialog",
          dialogSize: stored?.dialogSize === "wide" ? "wide" : "default",
        };
      },
    },
  ),
);

// The dsh island installs its namespaced adapter (`multica.dsh.*`, M-360) when
// CoreProvider mounts — after this module's persist hydration has already read
// the bare origin and found nothing. Without the re-read, the opening
// capability's migration effect then sees the defaults and writes "tab" over
// a Side preview choice it never read, so the choice died on the island's
// every reload (M-336). The re-read follows the adapter swap the way the
// workspace-scoped stores follow a workspace switch.
onDefaultStorageAdapterChanged(() => void useIssueOpeningStore.persist.rehydrate());
