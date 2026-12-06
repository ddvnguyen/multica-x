import type { LocaleAdapter, StorageAdapter } from "../fork";

/**
 * The panel's language preference.
 *
 * A webview has no Multica cookie and shares none with the web app, so the
 * reader's choice lives in the extension's own storage (the same
 * `HostStorageProvider` map every panel reads and the host persists). Without
 * an adapter `useLocaleAdapter` throws, which is what made Settings →
 * Preferences render as the error boundary (M-154 hit the same in the dsh
 * island; M-741 slice 2 review hit it here).
 */

/** Storage key, inside the extension's own storage namespace. */
export const LOCALE_STORAGE_KEY = "locale";

export function createPanelLocaleAdapter(storage: StorageAdapter): LocaleAdapter {
  return {
    getUserChoice() {
      return storage.getItem(LOCALE_STORAGE_KEY);
    },
    getSystemPreferences() {
      if (typeof navigator === "undefined") return [];
      const languages = navigator.languages ?? [];
      return languages.length > 0 ? [...languages] : [navigator.language];
    },
    persist(locale) {
      storage.setItem(LOCALE_STORAGE_KEY, locale);
      // The shared switcher reloads the document, but VS Code re-serves the
      // HTML it already holds — boot's storage snapshot would still name the
      // old language. Reopening through the host re-reads the stored choice,
      // which is the same reload the reader asked for. Loaded lazily, and only
      // with a document, so this module stays loadable without a webview host
      // (unit tests).
      if (typeof document === "undefined") return;
      void import("./bridge").then((bridge) => bridge.post({ kind: "reload" }));
    },
  };
}
