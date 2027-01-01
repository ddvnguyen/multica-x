import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { forwardRef, useImperativeHandle, useRef } from "react";

let storedDraftMessage = "saved draft";
let liveEditorMarkdown = "";
const feedbackMocks = vi.hoisted(() => ({
  getShareableUrl: vi.fn((path: string) => `https://app.example${path}`),
  push: vi.fn(),
  mutateAsync: vi.fn(),
  captureScreenshot: vi.fn(async (): Promise<{ blob: Blob; width: number; height: number } | null> => null),
  // The fragment the adapter reports for the page the modal is opened from.
  hash: { current: "" },
}));
// Deferred controlling the mock editor's in-flight upload: `reset` arms a new
// pending upload, `resolve` lands it so a test can watch the gate re-open.
const pendingUpload = vi.hoisted(() => {
  const deferred = {
    promise: Promise.resolve() as Promise<void>,
    resolve: () => {},
    reset() {
      deferred.promise = new Promise<void>((res) => {
        deferred.resolve = res;
      });
    },
  };
  return deferred;
});

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { changeLanguage: vi.fn() } }),
  Trans: ({ children }: { children: any }) => children,
  initReactI18next: { type: "3rdParty", init: vi.fn() },
}));

vi.mock("../i18n", () => ({
  useT: () => ({
    t: (selector: (resources: any) => string) =>
      selector({
        modals: {
          feedback: {
            toast_open_issue: "Open issue",
            report_type: "Type",
            report_type_aria: "Report type",
            report_severity: "Severity",
            report_severity_aria: "Severity (optional)",
            report_include_screenshot: "Include screenshot",
            report_include_screenshot_hint: "Captures this dialog.",
            report_include_logs: "Include recent errors and API calls",
          },
        },
        feedback: {
          title: "Feedback",
          github_hint_prefix: "Prefer GitHub? ",
          github_hint_link: "Open an issue",
          placeholder: "Tell us what happened",
          toast_uploading: "Uploading",
          toast_too_long: "Too long",
          toast_sent: "Sent",
          toast_failed: "Failed",
          sending: "Sending",
          send: "Send",
          report_type: "Type",
          report_type_aria: "Report type",
          report_severity: "Severity",
          report_severity_aria: "Severity (optional)",
          report_include_screenshot: "Include screenshot",
          report_include_screenshot_hint: "Captures this dialog.",
          report_include_logs: "Include recent errors and API calls",
          report_screenshot_attached: "Screenshot attached",
          view_reports: "View reports",
        },
        // The `editor` namespace's shared upload-gate copy. This mock ignores
        // the namespace argument, so both bundles live in one object.
        upload: {
          in_progress: "Uploading…",
        },
      }),
  }),
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "ws1", slug: "test-workspace" }),
  // The modal navigates through the path builders, never a literal path.
  useWorkspacePaths: () => ({
    reports: () => "/test-workspace/reports",
    issueDetail: (ref: string) => `/test-workspace/issues/${ref}`,
  }),
  issueRouteRef: (issue: { identifier?: string | null }) => issue.identifier ?? "",
}));
// Only the adapter is stubbed: `currentPath()` stays real, because how it
// composes pathname + search + fragment is exactly what these tests check.
vi.mock("../navigation", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../navigation")>()),
  useOptionalNavigation: () => ({
    pathname: "/test-workspace/projects/project-1",
    searchParams: new URLSearchParams("view=board"),
    hash: feedbackMocks.hash.current,
    getShareableUrl: feedbackMocks.getShareableUrl,
    push: feedbackMocks.push,
  }),
}));
vi.mock("@multica/core/hooks/use-file-upload", () => ({
  useFileUpload: () => ({ uploadWithToast: vi.fn() }),
}));
vi.mock("@multica/core/api", () => ({ api: {} }));
vi.mock("sonner", () => ({ toast: { info: vi.fn(), error: vi.fn(), success: vi.fn() } }));
vi.mock("@multica/core/feedback", () => ({
  FEEDBACK_KINDS: ["bug", "feature", "general", "praise"] as const,
  FEEDBACK_REPORT_TYPES: ["mmx", "workflow", "mcp", "other"] as const,
  FEEDBACK_REPORT_SEVERITIES: ["low", "medium", "high", "critical"] as const,
  collectHostContext: (opts?: { version?: string; workspace?: string }) => ({
    host: "browser",
    version: opts?.version,
    workspace: opts?.workspace,
    route: "/",
    viewport: "1280x800",
  }),
  collectReportLogs: () => ({ errors: [], api: [] }),
  captureReportScreenshot: feedbackMocks.captureScreenshot,
  isFeedbackContext: (value: unknown) =>
    typeof value === "object" &&
    value !== null &&
    "kind" in value &&
    value.kind === "desktop_route_error",
  useCreateFeedback: () => ({ isPending: false, mutateAsync: feedbackMocks.mutateAsync }),
  useFeedbackDraftStore: (selector: any) =>
    selector({ draft: { message: storedDraftMessage }, setDraft: vi.fn(), clearDraft: vi.fn() }),
}));
vi.mock("../editor", async () => {
  // Real submit gate (pure React) driven by the mock editor's
  // `hasActiveUploads` / `onUploadingChange`.
  const uploadGate = await vi.importActual<typeof import("../editor/use-upload-gate")>(
    "../editor/use-upload-gate",
  );
  const ContentEditor = forwardRef(({ defaultValue, onSubmit, onUploadingChange }: any, ref) => {
    liveEditorMarkdown = defaultValue;
    // Mirrors the real editor: the placeholder node is in the doc from before
    // the await until the upload settles, and the host hears about it through
    // onUploadingChange rather than polling.
    const inFlightRef = useRef(0);
    useImperativeHandle(ref, () => ({
      hasActiveUploads: () => inFlightRef.current > 0,
      // Placeholder rebuild contract: the real handle draws a card for an
      // upload the document is not showing and reports whether it landed.
      // Mocks track ids only — no document to draw into.
      insertUploadPlaceholder: () => true,
      settleUploadPlaceholder: () => false,
      getMarkdown: () => liveEditorMarkdown,
      uploadFile: async () => {
        inFlightRef.current += 1;
        if (inFlightRef.current === 1) onUploadingChange?.(true);
        try {
          await pendingUpload.promise;
        } finally {
          inFlightRef.current -= 1;
          if (inFlightRef.current === 0) onUploadingChange?.(false);
        }
      },
    }));
    return (
      <textarea
        aria-label="feedback editor"
        defaultValue={defaultValue}
        onChange={(event) => { liveEditorMarkdown = event.currentTarget.value; }}
        onKeyDown={(event) => {
          if (event.key === "Enter" && event.metaKey) void onSubmit?.();
        }}
      />
    );
  });
  ContentEditor.displayName = "MockContentEditor";
  return {
    ...uploadGate,
    useEditorUpload: () => ({
      uploadWithToast: vi.fn(),
      upload: vi.fn(),
      uploading: false,
    }),
    ContentEditor,
    useFileDropZone: () => ({ isDragOver: false, dropZoneProps: {} }),
    FileDropOverlay: () => null,
    FileUploadButton: () => <button type="button">Upload</button>,
  };
});

import { FeedbackModal } from "./feedback";

describe("FeedbackModal", () => {
  beforeEach(() => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    feedbackMocks.mutateAsync.mockReset().mockResolvedValue(undefined);
    feedbackMocks.getShareableUrl.mockClear();
    feedbackMocks.push.mockReset();
    feedbackMocks.hash.current = "";
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("uses a crash-report initialMessage when there is no saved draft", () => {
    storedDraftMessage = "";

    render(<FeedbackModal onClose={vi.fn()} initialMessage="kind: desktop_route_error" />);

    expect(screen.getByLabelText("feedback editor")).toHaveValue("kind: desktop_route_error");
  });

  it("does not overwrite an existing feedback draft when crash report context is provided", () => {
    storedDraftMessage = "saved draft";

    render(<FeedbackModal onClose={vi.fn()} initialMessage="kind: desktop_route_error" />);

    expect(screen.getByLabelText("feedback editor")).toHaveValue(
      "saved draft\n\n---\n\nkind: desktop_route_error",
    );
  });

  it("submits the editor's latest markdown before debounced state catches up", async () => {
    storedDraftMessage = "";
    render(<FeedbackModal onClose={vi.fn()} />);

    const editor = screen.getByLabelText("feedback editor");
    fireEvent.change(editor, { target: { value: "fresh feedback" } });
    fireEvent.keyDown(editor, { key: "Enter", metaKey: true });

    await waitFor(() => {
      expect(feedbackMocks.mutateAsync).toHaveBeenCalledWith(
        expect.objectContaining({ message: "fresh feedback" }),
      );
    });
  });

  it("submits the platform shareable URL instead of the renderer URL", async () => {
    storedDraftMessage = "";
    render(<FeedbackModal onClose={vi.fn()} />);

    const editor = screen.getByLabelText("feedback editor");
    fireEvent.change(editor, { target: { value: "Desktop feedback" } });
    fireEvent.keyDown(editor, { key: "Enter", metaKey: true });

    await waitFor(() => {
      expect(feedbackMocks.getShareableUrl).toHaveBeenCalledWith(
        "/test-workspace/projects/project-1?view=board",
      );
      expect(feedbackMocks.mutateAsync).toHaveBeenCalledWith(
        expect.objectContaining({
          url: "https://app.example/test-workspace/projects/project-1?view=board",
        }),
      );
    });
  });

  // MUL-6784: rebuilding the URL from pathname + search alone downgraded a
  // `#comment-…` deep link to the whole issue, so a report sent from one
  // comment no longer said which one. Desktop cannot fall back to
  // `window.location` for the fragment — its renderer is a MemoryRouter over a
  // file:// page — so the adapter has to carry it.
  it("keeps the comment fragment of the page the report was sent from", async () => {
    storedDraftMessage = "";
    feedbackMocks.hash.current = "#comment-c1";
    render(<FeedbackModal onClose={vi.fn()} />);

    const editor = screen.getByLabelText("feedback editor");
    fireEvent.change(editor, { target: { value: "Broken on this comment" } });
    fireEvent.keyDown(editor, { key: "Enter", metaKey: true });

    await waitFor(() => {
      expect(feedbackMocks.mutateAsync).toHaveBeenCalledWith(
        expect.objectContaining({
          url: "https://app.example/test-workspace/projects/project-1?view=board#comment-c1",
        }),
      );
    });
  });

  it("forwards structured diagnostic context without putting it in the message", async () => {
    storedDraftMessage = "";
    const context = {
      kind: "desktop_route_error" as const,
      trigger: "route-errorElement",
      error: {
        name: "Error",
        message: "route render exploded",
        stack: "Error: route render exploded",
      },
    };
    render(
      <FeedbackModal
        onClose={vi.fn()}
        data={{ kind: "bug", context }}
      />,
    );

    const editor = screen.getByLabelText("feedback editor");
    expect(editor).toHaveValue("");
    fireEvent.change(editor, { target: { value: "I clicked an issue link." } });
    fireEvent.keyDown(editor, { key: "Enter", metaKey: true });

    await waitFor(() => {
      expect(feedbackMocks.mutateAsync).toHaveBeenCalledWith(
        expect.objectContaining({
          message: "I clicked an issue link.",
          kind: "bug",
          context,
        }),
      );
    });
  });

  // MUL-4808 — Feedback refused to submit mid-upload inside the handler, but
  // the Send button stayed enabled, so the only signal was a toast fired after
  // a click that looked like it should have worked.
  describe("upload submit gate", () => {
    function startPendingUpload() {
      pendingUpload.reset();
      // The modal renders through a portal, so its file input lives on
      // document.body rather than under render()'s container.
      const input = document.body.querySelector('input[type="file"]');
      if (!input) throw new Error("Expected a file input to render");
      fireEvent.change(input, {
        target: { files: [new File(["x"], "shot.png", { type: "image/png" })] },
      });
    }

    it("disables Send and shows Uploading… while an upload is in flight", async () => {
      // Seeded through the draft so `message` is non-empty on mount — that
      // isolates the disabled state to the upload gate rather than the
      // empty-content check.
      storedDraftMessage = "here's a screenshot";
      render(<FeedbackModal onClose={vi.fn()} />);

      startPendingUpload();

      const send = await screen.findByRole("button", { name: "Uploading…" });
      await waitFor(() => expect(send).toBeDisabled());
      expect(send).toHaveAttribute("aria-busy", "true");

      await act(async () => { pendingUpload.resolve(); });
      await waitFor(() =>
        expect(screen.getByRole("button", { name: "Send" })).not.toBeDisabled(),
      );
    });

    it("blocks the Cmd+Enter path while an upload is in flight", async () => {
      storedDraftMessage = "here's a screenshot";
      render(<FeedbackModal onClose={vi.fn()} />);
      const editor = screen.getByLabelText("feedback editor");

      startPendingUpload();

      fireEvent.keyDown(editor, { key: "Enter", metaKey: true });
      await Promise.resolve();
      expect(feedbackMocks.mutateAsync).not.toHaveBeenCalled();

      await act(async () => { pendingUpload.resolve(); });
      fireEvent.keyDown(editor, { key: "Enter", metaKey: true });
      await waitFor(() => expect(feedbackMocks.mutateAsync).toHaveBeenCalled());
    });
  });

  describe("report-issue tracer (M-788 S1)", () => {
    it("shows Type/Severity pickers only in report mode", () => {
      storedDraftMessage = "";
      const { rerender } = render(<FeedbackModal onClose={vi.fn()} />);
      expect(screen.queryByLabelText("Report type")).toBeNull();

      rerender(<FeedbackModal onClose={vi.fn()} data={{ report: true }} />);
      expect(screen.getByLabelText("Report type")).toHaveValue("mmx");
      expect(screen.getByLabelText("Severity (optional)")).toHaveValue("");
    });

    it("submits type, severity and host context in report mode", async () => {
      storedDraftMessage = "";
      render(<FeedbackModal onClose={vi.fn()} data={{ report: true }} />);
      const editor = screen.getByLabelText("feedback editor");
      fireEvent.change(editor, { target: { value: "island crashed" } });

      fireEvent.change(screen.getByLabelText("Report type"), { target: { value: "workflow" } });
      fireEvent.change(screen.getByLabelText("Severity (optional)"), { target: { value: "high" } });
      // The mock editor resets its module-level markdown on every parent
      // re-render (mirrors defaultValue), so seed it after the select changes.
      liveEditorMarkdown = "island crashed";
      fireEvent.keyDown(editor, { key: "Enter", metaKey: true });

      await waitFor(() => expect(feedbackMocks.mutateAsync).toHaveBeenCalled());
      const payload = feedbackMocks.mutateAsync.mock.calls[0]![0];
      expect(payload.type).toBe("workflow");
      expect(payload.severity).toBe("high");
      expect(payload.host.host).toBe("browser");
      expect(typeof payload.host.viewport).toBe("string");
    });

    it("omits type/severity/host outside report mode", async () => {
      storedDraftMessage = "";
      render(<FeedbackModal onClose={vi.fn()} />);
      const legacyEditor = screen.getByLabelText("feedback editor");
      fireEvent.change(legacyEditor, { target: { value: "legacy praise" } });
      liveEditorMarkdown = "legacy praise";
      fireEvent.keyDown(legacyEditor, { key: "Enter", metaKey: true });

      await waitFor(() => expect(feedbackMocks.mutateAsync).toHaveBeenCalled());
      const payload = feedbackMocks.mutateAsync.mock.calls[0]![0];
      expect(payload.type).toBeUndefined();
      expect(payload.severity).toBeUndefined();
      expect(payload.host).toBeUndefined();
    });
  });

  describe("report attachments (M-789 S2)", () => {
    async function submitReport() {
      storedDraftMessage = "";
      render(<FeedbackModal onClose={vi.fn()} data={{ report: true }} />);
      const editor = screen.getByLabelText("feedback editor");
      fireEvent.change(editor, { target: { value: "island crashed" } });
      liveEditorMarkdown = "island crashed";
      fireEvent.keyDown(editor, { key: "Enter", metaKey: true });
      await waitFor(() => expect(feedbackMocks.mutateAsync).toHaveBeenCalled());
      return feedbackMocks.mutateAsync.mock.calls[0]![0];
    }

    it("shows screenshot/logs checkboxes only in report mode", () => {
      storedDraftMessage = "";
      render(<FeedbackModal onClose={vi.fn()} />);
      expect(screen.queryByLabelText("Include screenshot")).toBeNull();
      expect(screen.queryByLabelText("Include recent errors and API calls")).toBeNull();
    });

    it("attaches screenshot and logs by default in report mode", async () => {
      const blob = new Blob(["png"], { type: "image/png" });
      feedbackMocks.captureScreenshot.mockResolvedValue({ blob, width: 800, height: 600 });
      const payload = await submitReport();
      expect(feedbackMocks.captureScreenshot).toHaveBeenCalled();
      expect(payload.screenshot).toBe(blob);
      expect(payload.client_logs).toEqual({ errors: [], api: [] });
    });

    it("submits without screenshot when capture fails", async () => {
      feedbackMocks.captureScreenshot.mockResolvedValue(null);
      const payload = await submitReport();
      expect(payload.screenshot).toBeUndefined();
      expect(payload.client_logs).toEqual({ errors: [], api: [] });
    });

    it("omits screenshot and logs when unticked", async () => {
      storedDraftMessage = "";
      render(<FeedbackModal onClose={vi.fn()} data={{ report: true }} />);
      fireEvent.click(screen.getByRole("checkbox", { name: "Include screenshot" }));
      fireEvent.click(screen.getByRole("checkbox", { name: "Include recent errors and API calls" }));

      const editor = screen.getByLabelText("feedback editor");
      fireEvent.change(editor, { target: { value: "no attachments" } });
      liveEditorMarkdown = "no attachments";
      // Clear leaked async completions from prior report-mode submits: each
      // submit's capture resolves in a later microtask, so isolate this one.
      feedbackMocks.captureScreenshot.mockClear();
      feedbackMocks.mutateAsync.mockClear();
      fireEvent.keyDown(editor, { key: "Enter", metaKey: true });

      await waitFor(() => expect(feedbackMocks.mutateAsync).toHaveBeenCalled());
      const payload = feedbackMocks.mutateAsync.mock.calls[0]![0];
      expect(feedbackMocks.captureScreenshot).not.toHaveBeenCalled();
      expect(payload.screenshot).toBeUndefined();
      expect(payload.client_logs).toBeUndefined();
    });
  });
});
