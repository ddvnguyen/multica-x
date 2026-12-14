import { create } from "zustand";
import { createJSONStorage, persist } from "zustand/middleware";
import { defaultStorage } from "../../platform/storage";

/**
 * Whether the run dialog shows the insight surfaces: the Trajectory and
 * Context tabs, their charts and the step-telemetry strip.
 *
 * A personal reading preference like the timeline order, not a per-issue
 * setting: it is one switch for every run and persists through
 * `defaultStorage`. On by default, so the feature is unchanged until someone
 * turns it off; turning it off leaves the plain Transcript tab, which is the
 * dialog's original surface.
 *
 * Gating is render-only — the insight queries stay cheap when off because the
 * dialog only enables them while a tab that reads them is visible.
 */
interface InsightTabsStore {
  enabled: boolean;
  setEnabled: (enabled: boolean) => void;
}

export const useInsightTabsStore = create<InsightTabsStore>()(
  persist(
    (set) => ({
      enabled: true,
      setEnabled: (enabled) => set({ enabled }),
    }),
    {
      name: "multica_insight_tabs",
      storage: createJSONStorage(() => defaultStorage),
    },
  ),
);
