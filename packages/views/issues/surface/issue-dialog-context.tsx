"use client";

import { createContext, useContext } from "react";

/**
 * M-920: opens an issue in the modal overlay instead of navigating.
 *
 * The dialog host owns the state (like the peek host owns `peekId`); rows and
 * cards only need the opener, so a plain click can land in the dialog wherever
 * the user chose "Open in dialog" in Settings → Preferences.
 */
export interface IssueDialogActions {
  open: (issueId: string) => void;
  close: () => void;
}

export const IssueDialogActionsContext = createContext<IssueDialogActions | null>(null);

/** `null` where no dialog host is mounted, so links keep their normal meaning. */
export function useIssueDialogActions() {
  return useContext(IssueDialogActionsContext);
}
