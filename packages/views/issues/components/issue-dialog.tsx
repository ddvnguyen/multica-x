"use client";

import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { AnimatePresence, motion } from "motion/react";
import { ArrowUpRight, ChevronDown, ChevronUp, Maximize2, Minimize2, X } from "@multica/ui/icons";
import { Button, buttonVariants } from "@multica/ui/components/ui/button";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@multica/ui/components/ui/tooltip";
import { ErrorBoundary } from "@multica/ui/components/common/error-boundary";
import {
  createShortcutChord,
  isEditableShortcutTarget,
} from "@multica/core/shortcuts";
import { isImeComposing } from "@multica/core/utils";
import { useModalStore } from "@multica/core/modals";
import { useIssueOpeningStore } from "@multica/core/issues/stores/issue-opening-store";
import { useReducedMotion } from "@multica/core/appearance";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { useIssueRouteRef } from "@multica/core/issues/canonical-id";
import { cn } from "@multica/ui/lib/utils";
import { UI_EASE_OUT, UI_MOTION_DURATION } from "@multica/ui/lib/motion";
import { useT } from "../../i18n";
import { AppLink } from "../../navigation";
import { ShortcutKeycaps } from "../../common/shortcut-keycaps";
import { IssueDetail } from "./issue-detail";
import {
  IssueDialogActionsContext,
  type IssueDialogActions,
} from "../surface/issue-dialog-context";
import {
  hasIssueInColumns,
  locateInColumns,
  useIssuePeekColumns,
} from "../surface/peek-context";

const NEXT_KEY = createShortcutChord("J");
const PREV_KEY = createShortcutChord("K");
const CLOSE_KEY = createShortcutChord("Escape");

/**
 * M-920: the "Open in dialog" destination — a modal panel over the current
 * view, with no route change and no new tab. It hosts the same `IssueDetail` as
 * the side peek, so editing, comments and agent runs work identically.
 *
 * The size toggle switches between the compact default width and Wide (~2/3
 * of the viewport, anchored right like a GitHub Projects panel); the choice is
 * persisted in the opening store. The header is the detail's own
 * `BreadcrumbHeader` — leading J/K nav and trailing size/full-page/close
 * arrive as `leadingAction`/`trailingActions`, exactly like the peek panel,
 * so there is a single header, not a dialog bar above it.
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
  const { t: tMoct } = useT("moct");
  const reduceMotion = useReducedMotion();
  const dialogSize = useIssueOpeningStore((s) => s.dialogSize);
  const wide = dialogSize === "wide";
  const columns = useIssuePeekColumns();
  const dialogRef = useRef<HTMLDivElement>(null);

  // Advance off a deleted issue the way the peek does: land on the next (or
  // previous) surviving item, or close when none remains. The list/board cache
  // can prune the deleted row before `onDelete` fires, so fall back to the
  // last known neighbours.
  const columnsRef = useRef(columns);
  columnsRef.current = columns;
  const lastNeighboursRef = useRef<{
    issueId: string;
    nextId: string | null;
    prevId: string | null;
  } | null>(null);
  const position = useMemo(
    () => locateInColumns(columns, issueId),
    [columns, issueId],
  );
  if (!issueId) {
    lastNeighboursRef.current = null;
  } else if (position) {
    lastNeighboursRef.current = {
      issueId,
      nextId: position.nextId,
      prevId: position.prevId,
    };
  }

  const handleDelete = useCallback(
    (deletedId: string) => {
      const cols = columnsRef.current;
      const pos = locateInColumns(cols, deletedId);
      const fallback =
        lastNeighboursRef.current?.issueId === deletedId
          ? lastNeighboursRef.current
          : null;
      for (const candidate of [
        pos?.nextId,
        pos?.prevId,
        fallback?.nextId,
        fallback?.prevId,
      ]) {
        if (
          candidate &&
          candidate !== deletedId &&
          hasIssueInColumns(cols, candidate)
        ) {
          onNavigate(candidate);
          return;
        }
      }
      onClose();
    },
    [onClose, onNavigate],
  );

  // J / K step through the view's published order, matching the peek, so a
  // reader can review issues without closing and reopening the dialog.
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.repeat || isImeComposing(event)) return;
      if (event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
      if (isEditableShortcutTarget(event.target)) return;
      // Yield to genuinely nested popups/modal layers; the dialog itself keeps
      // J/K/Esc so its own handler below runs.
      if (document.querySelector("[data-base-ui-inert]") !== null) return;
      if (
        event.target instanceof Element &&
        event.target.closest(
          '[role="menu"], [role="listbox"], [role="alertdialog"], [data-slot="popover-content"], [role="dialog"]:not([data-issue-dialog])',
        )
      )
        return;
      if (useModalStore.getState().modal) return;
      if (event.key === "Escape") {
        event.preventDefault();
        onClose();
        return;
      }
      if (event.key.toUpperCase() !== "J" && event.key.toUpperCase() !== "K") return;
      const current = locateInColumns(columnsRef.current, issueId);
      const target =
        event.key.toUpperCase() === "J" ? current?.nextId : current?.prevId;
      if (target) {
        event.preventDefault();
        onNavigate(target);
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [issueId, onNavigate, onClose]);

  // Move focus into the dialog on open so its keys are owned by it (and the
  // list cursor's capture listener yields; see issue-cursor.tsx). Restore on
  // issueId change, since IssueDetail unmounts the nav/actions.
  useEffect(() => {
    if (!dialogRef.current?.contains(document.activeElement)) {
      dialogRef.current?.focus();
    }
  }, [issueId]);

  return (
    <motion.div
      data-issue-dialog-overlay=""
      className="fixed inset-0 z-40 flex justify-end bg-black/30 backdrop-blur-[1px] pt-[env(safe-area-inset-top)] pr-[env(safe-area-inset-right)] pb-[env(safe-area-inset-bottom)] pl-[env(safe-area-inset-left)]"
      initial={{ opacity: 0 }}
      animate={{ opacity: 1, transition: { duration: UI_MOTION_DURATION.fast } }}
      exit={{ opacity: 0, transition: { duration: UI_MOTION_DURATION.fast } }}
      onClick={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <motion.div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={tMoct(($) => $.issues.dialog.title)}
        data-issue-dialog=""
        data-size={dialogSize}
        className={cn(
          "m-2 flex min-h-0 flex-col overflow-hidden rounded-xl bg-background shadow-floating ring-1 ring-floating-border",
          wide
            ? "w-[min(66.667vw,calc(100vw-1rem))]"
            : "w-[min(640px,calc(100vw-1rem))]",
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
        <div className="flex min-h-0 flex-1 flex-col">
          <ErrorBoundary resetKeys={[issueId]}>
            <IssueDetail
              key={issueId}
              issueId={issueId}
              layoutId="issue-dialog"
              variant="dialog"
              dialogWide={wide}
              defaultSidebarOpen={wide}
              leadingAction={
                <IssueDialogNav issueId={issueId} onNavigate={onNavigate} />
              }
              trailingActions={
                <IssueDialogTrailingActions issueId={issueId} onClose={onClose} />
              }
              onDelete={() => handleDelete(issueId)}
            />
          </ErrorBoundary>
        </div>
      </motion.div>
    </motion.div>
  );
}

/** Previous / next issue in the published order, matching the peek's J/K. */
function IssueDialogNav({
  issueId,
  onNavigate,
}: {
  issueId: string;
  onNavigate: (issueId: string) => void;
}) {
  const { t } = useT("issues");
  const columns = useIssuePeekColumns();
  const position = useMemo(
    () => locateInColumns(columns, issueId),
    [columns, issueId],
  );
  const steps = [
    { label: t(($) => $.peek.previous), shortcut: PREV_KEY, target: position?.prevId },
    { label: t(($) => $.peek.next), shortcut: NEXT_KEY, target: position?.nextId },
  ];

  return (
    <div className="flex shrink-0 items-center">
      {steps.map(({ label, shortcut, target }) => (
        <Tooltip key={shortcut.key}>
          <TooltipTrigger
            render={
              <Button
                variant="ghost"
                size="icon-sm"
                className="text-muted-foreground"
                aria-label={label}
                disabled={!target}
                onClick={() => target && onNavigate(target)}
              >
                {shortcut.key === "K" ? (
                  <ChevronUp aria-hidden="true" />
                ) : (
                  <ChevronDown aria-hidden="true" />
                )}
              </Button>
            }
          />
          <TooltipContent side="bottom">
            {label}
            <ShortcutKeycaps shortcut={shortcut} decorative className="ml-1.5" />
          </TooltipContent>
        </Tooltip>
      ))}
      {position && (
        <span className="ml-1 text-caption tabular-nums text-muted-foreground">
          {`${position.index} / ${position.total}`}
        </span>
      )}
    </div>
  );
}

function IssueDialogTrailingActions({
  issueId,
  onClose,
}: {
  issueId: string;
  onClose: () => void;
}) {
  const { t } = useT("issues");
  const { t: tMoct2 } = useT("moct");
  const dialogSize = useIssueOpeningStore((s) => s.dialogSize);
  const setDialogSize = useIssueOpeningStore((s) => s.setDialogSize);
  const wide = dialogSize === "wide";
  const wsId = useWorkspaceId();
  const paths = useWorkspacePaths();
  const issueRef = useIssueRouteRef(wsId, issueId);

  const sizeLabel = wide
    ? tMoct2(($) => $.issues.dialog.size_default)
    : tMoct2(($) => $.issues.dialog.size_wide);
  const closeLabel = tMoct2(($) => $.issues.dialog.close);

  return (
    <>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              variant="ghost"
              size="icon-sm"
              className="text-muted-foreground"
              aria-label={sizeLabel}
              onClick={() => setDialogSize(wide ? "default" : "wide")}
            >
              {wide ? (
                <Minimize2 aria-hidden="true" />
              ) : (
                <Maximize2 aria-hidden="true" />
              )}
            </Button>
          }
        />
        <TooltipContent side="bottom">{sizeLabel}</TooltipContent>
      </Tooltip>
      <Tooltip>
        <TooltipTrigger
          render={
            <AppLink
              href={paths.issueDetail(issueRef)}
              aria-label={t(($) => $.peek.open_full_page)}
              className={cn(buttonVariants({ variant: "ghost", size: "icon-sm" }), "text-muted-foreground")}
            />
          }
        >
          <ArrowUpRight aria-hidden="true" />
        </TooltipTrigger>
        <TooltipContent side="bottom">{t(($) => $.peek.open_full_page)}</TooltipContent>
      </Tooltip>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              variant="ghost"
              size="icon-sm"
              className="text-muted-foreground"
              aria-label={closeLabel}
              onClick={onClose}
            >
              <X aria-hidden="true" />
            </Button>
          }
        />
        <TooltipContent side="bottom">
          {closeLabel}
          <ShortcutKeycaps shortcut={CLOSE_KEY} decorative className="ml-1.5" />
        </TooltipContent>
      </Tooltip>
    </>
  );
}
