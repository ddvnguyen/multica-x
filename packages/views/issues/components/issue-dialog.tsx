"use client";

import { useEffect, useMemo, useState, type ReactNode } from "react";
import { AnimatePresence, motion } from "motion/react";
import { Maximize2, Minimize2, X } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { ErrorBoundary } from "@multica/ui/components/common/error-boundary";
import {
  isEditableShortcutTarget,
  isPortalLayerShortcutTarget,
} from "@multica/core/shortcuts";
import { isImeComposing } from "@multica/core/utils";
import { useModalStore } from "@multica/core/modals";
import { useIssueOpeningStore } from "@multica/core/issues/stores/issue-opening-store";
import { useReducedMotion } from "@multica/core/appearance";
import { cn } from "@multica/ui/lib/utils";
import { UI_EASE_OUT, UI_MOTION_DURATION } from "@multica/ui/lib/motion";
import { useT } from "../../i18n";
import { IssueDetail } from "./issue-detail";
import {
  IssueDialogActionsContext,
  type IssueDialogActions,
} from "../surface/issue-dialog-context";
import {
  locateInColumns,
  useIssuePeekColumns,
} from "../surface/peek-context";

/**
 * M-920: the "Open in dialog" destination — a modal panel over the current
 * view, with no route change and no new tab. It hosts the same `IssueDetail` as
 * the side peek, so editing, comments and agent runs work identically.
 *
 * The size toggle switches between the compact default width and Wide (~2/3
 * of the viewport, anchored right like a GitHub Projects panel); the choice is
 * persisted in the opening store.
 */
export function IssueDialogHost({ children }: { children: ReactNode }) {
  const [openId, setOpenId] = useState<string | null>(null);
  const actions = useMemo<IssueDialogActions>(
    () => ({
      open: (issueId) => setOpenId(issueId),
      close: () => setOpenId(null),
    }),
    [],
  );
  return (
    <IssueDialogActionsContext.Provider value={actions}>
      {children}
      <AnimatePresence initial={false}>
        {openId && (
          <IssueDialog
            key="issue-dialog"
            issueId={openId}
            onNavigate={setOpenId}
            onClose={actions.close}
          />
        )}
      </AnimatePresence>
    </IssueDialogActionsContext.Provider>
  );
}

function IssueDialog({
  issueId,
  onNavigate,
  onClose,
}: {
  issueId: string;
  onNavigate: (issueId: string) => void;
  onClose: () => void;
}) {
  const { t } = useT("issues");
  const reduceMotion = useReducedMotion();
  const dialogSize = useIssueOpeningStore((s) => s.dialogSize);
  const setDialogSize = useIssueOpeningStore((s) => s.setDialogSize);
  const wide = dialogSize === "wide";
  const columns = useIssuePeekColumns();

  // J / K step through the view's published order, matching the peek, so a
  // reader can review issues without closing and reopening the dialog.
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.repeat || isImeComposing(event)) return;
      if (event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
      if (isEditableShortcutTarget(event.target)) return;
      if (isPortalLayerShortcutTarget(event.target)) return;
      if (useModalStore.getState().modal) return;
      if (event.key === "Escape") {
        event.preventDefault();
        onClose();
        return;
      }
      if (event.key.toUpperCase() !== "J" && event.key.toUpperCase() !== "K") return;
      const position = locateInColumns(columns, issueId);
      const target =
        event.key.toUpperCase() === "J" ? position?.nextId : position?.prevId;
      if (target) {
        event.preventDefault();
        onNavigate(target);
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [columns, issueId, onNavigate, onClose]);

  const closeLabel = t(($) => $.dialog.close);
  const sizeLabel = wide
    ? t(($) => $.dialog.size_default)
    : t(($) => $.dialog.size_wide);

  return (
    <motion.div
      data-issue-dialog-overlay=""
      className="fixed inset-0 z-40 flex justify-end bg-black/30 backdrop-blur-[1px]"
      initial={{ opacity: 0 }}
      animate={{ opacity: 1, transition: { duration: UI_MOTION_DURATION.fast } }}
      exit={{ opacity: 0, transition: { duration: UI_MOTION_DURATION.fast } }}
      onClick={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <motion.div
        role="dialog"
        aria-modal="true"
        aria-label={t(($) => $.dialog.title)}
        data-issue-dialog=""
        data-size={dialogSize}
        className={cn(
          "m-2 flex min-h-0 flex-col overflow-hidden rounded-xl bg-background shadow-[var(--floating-shadow)] ring-1 ring-floating-border",
          wide ? "w-[min(66vw,1200px)]" : "w-[min(640px,calc(100vw-1rem))]",
        )}
        initial={{
          opacity: 0,
          transform: reduceMotion ? "translateX(0)" : "translateX(24px)",
        }}
        animate={{
          opacity: 1,
          transform: "translateX(0)",
          transition: { duration: UI_MOTION_DURATION.standard, ease: UI_EASE_OUT },
        }}
        exit={{
          opacity: 0,
          transform: reduceMotion ? "translateX(0)" : "translateX(12px)",
          transition: { duration: UI_MOTION_DURATION.fast, ease: UI_EASE_OUT },
        }}
      >
        <div className="flex h-10 shrink-0 items-center justify-end gap-1 border-b px-2">
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={sizeLabel}
            title={sizeLabel}
            onClick={() => setDialogSize(wide ? "default" : "wide")}
          >
            {wide ? <Minimize2 aria-hidden="true" /> : <Maximize2 aria-hidden="true" />}
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={closeLabel}
            title={closeLabel}
            onClick={onClose}
          >
            <X aria-hidden="true" />
          </Button>
        </div>
        <div className="flex min-h-0 flex-1 flex-col">
          <ErrorBoundary resetKeys={[issueId]}>
            <IssueDetail
              key={issueId}
              issueId={issueId}
              variant="peek"
              defaultSidebarOpen={wide}
            />
          </ErrorBoundary>
        </div>
      </motion.div>
    </motion.div>
  );
}
