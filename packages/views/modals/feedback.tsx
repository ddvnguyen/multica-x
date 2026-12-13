"use client";

import { useRef, useState } from "react";
import { toast } from "sonner";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import { Button } from "@multica/ui/components/ui/button";
import { FileUploadButton } from "@multica/ui/components/common/file-upload-button";
import {
  ContentEditor,
  type ContentEditorRef,
  useFileDropZone,
  FileDropOverlay,
  useUploadGate,
  useEditorUpload,
} from "../editor";
import {
  useCreateFeedback,
  useFeedbackDraftStore,
  FEEDBACK_KINDS,
  FEEDBACK_REPORT_TYPES,
  FEEDBACK_REPORT_SEVERITIES,
  captureReportScreenshot,
  collectHostContext,
  collectReportLogs,
  isFeedbackContext,
  type FeedbackKind,
  type FeedbackReportSeverity,
  type FeedbackReportType,
} from "@multica/core/feedback";
import { useCurrentWorkspace, useWorkspacePaths, issueRouteRef } from "@multica/core/paths";
import { useConfigStore } from "@multica/core/config";
import { useT } from "../i18n";
import { useShortcut } from "@multica/core/shortcuts";
import { ShortcutKeycaps } from "../common/shortcut-keycaps";
import { currentPath, useOptionalNavigation } from "../navigation";

const MAX_MESSAGE_LEN = 10000;

const FEEDBACK_KIND_SET = new Set<FeedbackKind>(FEEDBACK_KINDS);

function composeFeedbackInitialMessage(draftMessage: string, incomingInitialMessage: string) {
  const draft = draftMessage.trim();
  const incoming = incomingInitialMessage.trim();
  if (!incoming) return draftMessage;
  if (!draft) return incomingInitialMessage;
  if (draft.includes(incoming)) return draftMessage;
  return `${draftMessage}

---

${incomingInitialMessage}`;
}

export function FeedbackModal({
  open = true,
  onClose,
  onOpenChangeComplete,
  data,
  initialMessage,
}: {
  open?: boolean;
  onClose: () => void;
  onOpenChangeComplete?: (open: boolean) => void;
  data?: Record<string, unknown> | null;
  initialMessage?: string;
}) {
  const sendShortcut = useShortcut("send");
  const { t } = useT("modals");
  const { t: tEditor } = useT("editor");
  const workspace = useCurrentWorkspace();
  const p = useWorkspacePaths();
  const navigation = useOptionalNavigation();
  const draft = useFeedbackDraftStore((s) => s.draft);
  const setDraft = useFeedbackDraftStore((s) => s.setDraft);
  const clearDraft = useFeedbackDraftStore((s) => s.clearDraft);

  const editorRef = useRef<ContentEditorRef>(null);
  const incomingInitialMessage =
    initialMessage ?? (typeof data?.initialMessage === "string" ? data.initialMessage : "");
  const kind = typeof data?.kind === "string" && FEEDBACK_KIND_SET.has(data.kind as FeedbackKind)
    ? (data.kind as FeedbackKind)
    : undefined;
  const context = isFeedbackContext(data?.context) ? data.context : undefined;
  // Report-issue tracer (M-788 S1): data.report opens the rail flow with
  // Type/Severity pickers. Help-menu feedback keeps the legacy bare form.
  const reportMode = data?.report === true;
  const [reportType, setReportType] = useState<FeedbackReportType>(
    typeof data?.reportType === "string" &&
      (FEEDBACK_REPORT_TYPES as readonly string[]).includes(data.reportType)
      ? (data.reportType as FeedbackReportType)
      : "mmx",
  );
  const [severity, setSeverity] = useState<FeedbackReportSeverity | "">(
    typeof data?.severity === "string" &&
      (FEEDBACK_REPORT_SEVERITIES as readonly string[]).includes(data.severity)
      ? (data.severity as FeedbackReportSeverity)
      : "",
  );
  // S2 attachments (report mode only): screenshot defaults on, logs default
  // on. Both are user-revocable per submit; a failed capture submits without
  // the PNG rather than blocking the report.
  const [includeScreenshot, setIncludeScreenshot] = useState(true);
  const [includeLogs, setIncludeLogs] = useState(true);
  const dialogRef = useRef<HTMLDivElement>(null);
  const serverVersion = useConfigStore((s) => s.serverVersion);
  const seededMessage = composeFeedbackInitialMessage(draft.message, incomingInitialMessage);
  const [message, setMessage] = useState(seededMessage);
  const { isDragOver, dropZoneProps } = useFileDropZone({
    onDrop: (files) => files.forEach((f) => editorRef.current?.uploadFile(f)),
  });
  const { uploadWithToast } = useEditorUpload();
  // The handler already refused to submit mid-upload, but the button stayed
  // clickable — so the only feedback was a toast fired after the click.
  const uploadGate = useUploadGate(editorRef);
  const mutation = useCreateFeedback();

  const canSubmit =
    message.trim().length > 0 &&
    message.length <= MAX_MESSAGE_LEN &&
    !mutation.isPending &&
    !uploadGate.uploading;

  const handleSubmit = async () => {
    // The button can use debounced `message` state, but the keyboard shortcut
    // must not: Command+Enter can arrive before ContentEditor's 150ms onUpdate
    // fires. The editor ref below is the submit-time source of truth.
    if (mutation.isPending) return;
    // Keep the toast on this path: the shortcut can fire while the button is
    // disabled and off-screen, so a silent no-op would read as a dead ⌘+Enter.
    if (uploadGate.isBlocked()) {
      toast.info(t(($) => $.feedback.toast_uploading));
      return;
    }
    // Read from the editor ref at submit time — `message` state lags 150ms
    // behind keystrokes due to `debounceMs`, so ⌘+Enter fired immediately
    // after typing would otherwise submit stale content.
    const latest = editorRef.current?.getMarkdown()?.trim() ?? "";
    if (!latest) return;
    if (latest.length > MAX_MESSAGE_LEN) {
      toast.error(t(($) => $.feedback.toast_too_long));
      return;
    }
    try {
      const browserUrl =
        typeof window !== "undefined" &&
        (window.location.protocol === "http:" ||
          window.location.protocol === "https:")
          ? window.location.href
          : undefined;
      const currentUrl = navigation
        ? navigation.getShareableUrl(currentPath(navigation))
        : browserUrl;
      // S2: capture + buffer attach in report mode only. The dialog node is
      // the capture target (never document: inside the dsh island a
      // document-level capture misses the shadow-root page). A null capture
      // submits text-only.
      let screenshot: Blob | null = null;
      if (reportMode && includeScreenshot) {
        const shot = await captureReportScreenshot(
          dialogRef.current?.querySelector<HTMLElement>('[role="dialog"]') ?? dialogRef.current,
        );
        screenshot = shot?.blob ?? null;
      }
      const result = await mutation.mutateAsync({
        message: latest,
        url: currentUrl,
        workspace_id: workspace?.id,
        kind,
        context,
        ...(reportMode
          ? {
              type: reportType,
              ...(severity ? { severity } : {}),
              host: collectHostContext({
                version: serverVersion || undefined,
                workspace: workspace?.id,
              }),
              ...(includeLogs ? { client_logs: collectReportLogs() } : {}),
              ...(screenshot ? { screenshot } : {}),
            }
          : {}),
      });
      clearDraft();
      const issueIdentifier = result?.issue_identifier;
      if (issueIdentifier && navigation) {
        toast.success(t(($) => $.feedback.toast_sent), {
          action: {
            label: t(($) => $.feedback.toast_open_issue, { identifier: issueIdentifier }),
            onClick: () => {
              navigation.push(p.issueDetail(issueRouteRef({ id: "", identifier: issueIdentifier })));
            },
          },
        });
      } else {
        toast.success(t(($) => $.feedback.toast_sent));
      }
      onClose();
    } catch (err) {
      const msg =
        err instanceof Error && err.message
          ? err.message
          : t(($) => $.feedback.toast_failed);
      toast.error(msg);
    }
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(v) => !v && onClose()}
      onOpenChangeComplete={onOpenChangeComplete}
    >
      <DialogContent ref={dialogRef} className="sm:max-w-2xl !h-[28rem] p-0 gap-0 flex flex-col overflow-hidden">
        <DialogHeader className="px-5 pt-4 pb-2 shrink-0">
          <DialogTitle>{t(($) => $.feedback.title)}</DialogTitle>
          <p className="mt-1 text-caption text-muted-foreground">
            {t(($) => $.feedback.github_hint_prefix)}
            <a
              href="https://github.com/multica-ai/multica/issues"
              target="_blank"
              rel="noopener noreferrer"
              className="text-brand underline decoration-brand/40 underline-offset-2 hover:decoration-brand"
            >
              {t(($) => $.feedback.github_hint_link)}
            </a>
          </p>
        </DialogHeader>
        {reportMode && (
          <div className="flex items-center gap-3 px-5 pb-2 shrink-0">
            <label className="flex items-center gap-2 text-caption text-muted-foreground">
              <span>{t(($) => $.feedback.report_type)}</span>
              <select
                value={reportType}
                onChange={(e) => setReportType(e.target.value as FeedbackReportType)}
                className="rounded-md border-1 border-border bg-background px-2 py-1 text-body"
                aria-label={t(($) => $.feedback.report_type_aria)}
              >
                {FEEDBACK_REPORT_TYPES.map((v) => (
                  <option key={v} value={v}>
                    {v}
                  </option>
                ))}
              </select>
            </label>
            <label className="flex items-center gap-2 text-caption text-muted-foreground">
              <span>{t(($) => $.feedback.report_severity)}</span>
              <select
                value={severity}
                onChange={(e) => setSeverity(e.target.value as FeedbackReportSeverity | "")}
                className="rounded-md border-1 border-border bg-background px-2 py-1 text-body"
                aria-label={t(($) => $.feedback.report_severity_aria)}
              >
                <option value="">—</option>
                {FEEDBACK_REPORT_SEVERITIES.map((v) => (
                  <option key={v} value={v}>
                    {v}
                  </option>
                ))}
              </select>
            </label>
          </div>
        )}
        {reportMode && (
          <div className="flex flex-col gap-1 px-5 pb-2 shrink-0">
            <label className="flex items-center gap-2 text-caption text-muted-foreground">
              <input
                type="checkbox"
                checked={includeScreenshot}
                onChange={(e) => setIncludeScreenshot(e.target.checked)}
                className="rounded-sm border-border"
              />
              <span>{t(($) => $.feedback.report_include_screenshot)}</span>
            </label>
            <p className="pl-6 text-caption text-muted-foreground">
              {t(($) => $.feedback.report_include_screenshot_hint)}
            </p>
            <label className="flex items-center gap-2 text-caption text-muted-foreground">
              <input
                type="checkbox"
                checked={includeLogs}
                onChange={(e) => setIncludeLogs(e.target.checked)}
                className="rounded-sm border-border"
              />
              <span>{t(($) => $.feedback.report_include_logs)}</span>
            </label>
          </div>
        )}
        <div className="flex-1 min-h-0 px-5 pb-3">
          <div
            {...dropZoneProps}
            className="relative h-full overflow-y-auto rounded-lg border-1 border-border transition-colors focus-within:border-brand"
          >
            <ContentEditor
              ref={editorRef}
              defaultValue={seededMessage}
              placeholder={t(($) => $.feedback.placeholder)}
              onUpdate={(md) => { setMessage(md); setDraft({ message: md }); }}
              onUploadFile={(file) => uploadWithToast(file)}
              onUploadingChange={uploadGate.onUploadingChange}
              onSubmit={handleSubmit}
              debounceMs={150}
              showBubbleMenu={false}
              className="px-3 py-2"
            />
            {isDragOver && <FileDropOverlay />}
          </div>
        </div>

        <div className="flex items-center justify-between px-4 py-3 border-t shrink-0">
          <div className="flex items-center gap-2">
            <FileUploadButton
              size="sm"
              multiple
              onSelect={(file) => editorRef.current?.uploadFile(file)}
            />
            {navigation && (
              <button
                type="button"
                className="text-caption text-brand underline"
                onClick={() => {
                  navigation.push(p.reports());
                  onClose();
                }}
              >
                {t(($) => $.feedback.view_reports)}
              </button>
            )}
          </div>
          <Button
            size="sm"
            onClick={handleSubmit}
            disabled={!canSubmit}
            aria-disabled={uploadGate.uploading || undefined}
            aria-busy={uploadGate.uploading || undefined}
          >
            {mutation.isPending
              ? t(($) => $.feedback.sending)
              : uploadGate.uploading
                ? tEditor(($) => $.upload.in_progress)
                : t(($) => $.feedback.send)}
            {sendShortcut ? (
              <ShortcutKeycaps
                shortcut={sendShortcut}
                decorative
                className="ml-1"
              />
            ) : null}
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  );
}
