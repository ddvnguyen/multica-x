"use client";

/**
 * Optional host routing for A2UI userActions (M-884/M-885).
 *
 * Mirrors AttachmentDownloadProvider (M-883 review): `RichContent` keeps its
 * narrow public API and no prop is threaded through it. A host surface wraps
 * the content in `A2uiActionProvider`; without one, interactive controls are
 * inert (the read-only default) and existing surfaces are unaffected.
 *
 * This module must stay free of `@a2ui/*` imports: `a2ui-block.tsx` imports it
 * into the static graph, while the processor stays behind the effect-driven
 * dynamic import in `a2ui-surface.tsx`.
 */

import { createContext, use, type ReactNode } from "react";
import type { A2uiUserAction } from "./schema";

/** Host handler for one dispatched A2UI userAction. */
export type A2uiActionHandler = (action: A2uiUserAction) => void | Promise<void>;

const A2uiActionContext = createContext<A2uiActionHandler | null>(null);

export function A2uiActionProvider({
  onAction,
  children,
}: {
  /** Absent/null: surfaces below stay read-only (no-op). */
  onAction?: A2uiActionHandler | null;
  children: ReactNode;
}) {
  return (
    <A2uiActionContext.Provider value={onAction ?? null}>
      {children}
    </A2uiActionContext.Provider>
  );
}

/** The enclosing host handler, or null when no provider is mounted. */
export function useA2uiActionHandler(): A2uiActionHandler | null {
  return use(A2uiActionContext);
}
