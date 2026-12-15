import { create } from "zustand";
import { createJSONStorage, persist } from "zustand/middleware";
import {
  defaultStorage,
  onDefaultStorageAdapterChanged,
} from "../../platform/storage";

export type IssueOpenMode = "page" | "peek" | "tab";

export const DOCKED_PEEK_WIDTH = { min: 380, default: 520, max: 880 } as const;

export function clampDockedPeekWidth(width: number): number {
  return Math.round(Math.min(DOCKED_PEEK_WIDTH.max, Math.max(DOCKED_PEEK_WIDTH.min, width)));
}

interface IssueOpeningState {
  openMode: IssueOpenMode;
  hasUserChoice: boolean;
  setOpenMode: (openMode: IssueOpenMode) => void;
  setDefaultOpenMode: (openMode: IssueOpenMode) => void;
  /** Width of the peek docked beside the Chat conversation. */
  dockedPeekWidth: number;
  setDockedPeekWidth: (width: number) => void;
}

// Like theme and comment-composer preferences, this personal navigation habit
// is saved on this device across workspaces. Existing users keep full pages.
export const useIssueOpeningStore = create<IssueOpeningState>()(
  persist(
    (set) => ({
      openMode: "page",
      hasUserChoice: false,
      setOpenMode: (openMode) => set({ openMode, hasUserChoice: true }),
      setDefaultOpenMode: (openMode) => set({ openMode }),
      dockedPeekWidth: DOCKED_PEEK_WIDTH.default,
      setDockedPeekWidth: (width) => set({ dockedPeekWidth: clampDockedPeekWidth(width) }),
    }),
    {
      name: "multica_issue_opening",
      storage: createJSONStorage(() => defaultStorage),
      partialize: ({ openMode, dockedPeekWidth }) => ({ openMode, dockedPeekWidth }),
      merge: (persisted, current) => {
        const saved = (persisted && typeof persisted === "object" ? persisted : {}) as Record<string, unknown>;
        return {
          ...current,
          openMode: saved.openMode === "peek" || saved.openMode === "tab"
            ? saved.openMode
            : "page",
          hasUserChoice: Boolean(saved && typeof saved === "object" &&
            "openMode" in saved &&
            (saved.openMode === "page" || saved.openMode === "peek" || saved.openMode === "tab")),
          dockedPeekWidth:
            typeof saved.dockedPeekWidth === "number" && Number.isFinite(saved.dockedPeekWidth)
              ? clampDockedPeekWidth(saved.dockedPeekWidth)
              : DOCKED_PEEK_WIDTH.default,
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
