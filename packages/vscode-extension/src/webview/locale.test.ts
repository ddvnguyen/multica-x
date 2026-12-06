// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { StorageAdapter } from "../fork";
import { LOCALE_STORAGE_KEY, createPanelLocaleAdapter } from "./locale";

function storage(initial: Record<string, string> = {}): StorageAdapter {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (key) => map.get(key) ?? null,
    setItem: (key, value) => void map.set(key, value),
    removeItem: (key) => void map.delete(key),
    keys: () => [...map.keys()],
  };
}

/**
 * Settings → Preferences reads `useLocaleAdapter()`, which throws without a
 * provider; that is what made the tab render as the error boundary (M-741
 * slice 2 review). These pin the adapter its selector needs.
 */
describe("createPanelLocaleAdapter", () => {
  it("reads and persists the reader's choice in the panel storage", () => {
    const store = storage();
    const adapter = createPanelLocaleAdapter(store);
    expect(adapter.getUserChoice()).toBeNull();
    adapter.persist("ja");
    expect(store.getItem(LOCALE_STORAGE_KEY)).toBe("ja");
    expect(createPanelLocaleAdapter(store).getUserChoice()).toBe("ja");
  });

  it("resolves the system preference when no choice was made", () => {
    const adapter = createPanelLocaleAdapter(storage());
    // Node has no `navigator.languages`; the adapter must still answer with a
    // list, never throw, so `pickLocale` falls back to the default locale.
    expect(Array.isArray(adapter.getSystemPreferences())).toBe(true);
  });
});
