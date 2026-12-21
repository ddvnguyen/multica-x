/**
 * The island's Light / Dark / System setting.
 *
 * The fork reads it through `next-themes`, whose provider writes to
 * `document.documentElement` — dsh's element. The island's build configs alias
 * `next-themes` to this module, so the setting applies to the island only.
 * "System" means "follow dsh".
 */
import { useSyncExternalStore, type ReactNode } from "react";
import { createIslandStorage, STORAGE_PREFIX } from "./storage";

export type ThemeMode = "light" | "dark" | "system";

const KEY = "theme";
const storage = createIslandStorage();
const listeners = new Set<() => void>();
let shellDark = false;

export function themeMode(): ThemeMode {
  const stored = storage.getItem(KEY);
  return stored === "light" || stored === "dark" ? stored : "system";
}

/** Whether the island draws dark, given what dsh is drawing. */
export function islandPrefersDark(dshDark: boolean): boolean {
  const mode = themeMode();
  const dark = mode === "system" ? dshDark : mode === "dark";
  if (shellDark !== dshDark) {
    shellDark = dshDark;
    emit();
  }
  return dark;
}

export function setThemeMode(mode: string): void {
  try {
    storage.setItem(KEY, mode);
  } catch {
    // Storage may be unavailable (private mode, quota); ignore and still emit.
  }
  emit();
}

export function subscribeThemeMode(listener: () => void): () => void {
  const onStorage = (event: StorageEvent) => {
    if (event.key === STORAGE_PREFIX + KEY) listener();
  };
  listeners.add(listener);
  window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", onStorage);
  };
}

function emit(): void {
  listeners.forEach((listener) => listener());
}

function snapshot(): string {
  return `${themeMode()} ${shellDark ? "dark" : "light"}`;
}

/** The subset of `next-themes`' `useTheme` the fork reads. */
export function useTheme() {
  const [mode, shell] = useSyncExternalStore(subscribeThemeMode, snapshot).split(" ") as [
    ThemeMode,
    "light" | "dark",
  ];
  return {
    theme: mode,
    resolvedTheme: mode === "system" ? shell : mode,
    setTheme: setThemeMode,
    themes: ["light", "dark", "system"],
  };
}

/** `next-themes`' provider, without its writes to the document. */
export function ThemeProvider({ children }: { children?: ReactNode }) {
  return children;
}
