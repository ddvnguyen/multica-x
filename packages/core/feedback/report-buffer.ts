/**
 * Prod report log buffer for the report-issue flow (M-789 S2).
 *
 * A tiny always-on ring buffer: the last ~50 console errors/warns, uncaught
 * errors/rejections, and the last ~30 API calls. Sent only when the user
 * submits a report with "include logs" ticked; nothing leaves the client
 * otherwise. Redaction reuses the dev-recorder rules (redactPath for API
 * paths, redactText for messages) so the feedback row never stores tokens.
 *
 * Deliberately separate from dev-recorder: that recorder is dev-toolbar-only
 * (installed by use-dev-metrics) and records bodies, payloads, navigations —
 * far more than a user consented to attach to a report. This buffer starts
 * with the app, records only what a report needs, and costs one small array
 * per event class.
 */

import { getApiRequestObserver, setApiRequestObserver } from "../api/request-observer";
import type { ApiRequestObserver } from "../api/request-observer";
import { redactPath } from "../diagnostics/dev-recorder";
import { redactText } from "../analytics/redact-exception";

export interface ReportLogError {
  at: number;
  source: "console.error" | "console.warn" | "uncaught" | "rejection";
  message: string;
}

export interface ReportAPICall {
  method: string;
  path: string;
  status: number | null;
  duration_ms: number;
}

export interface ReportLogBuffer {
  errors: ReportLogError[];
  api: ReportAPICall[];
}

const MAX_ERRORS = 50;
const MAX_API_CALLS = 30;
const MAX_MESSAGE_CHARS = 1000;

interface PendingCall {
  method: string;
  path: string;
  startedAt: number;
}

const errors: ReportLogError[] = [];
const apiCalls: ReportAPICall[] = [];
const pending = new Map<string, PendingCall>();
let installed = false;

function truncateMessage(message: string): string {
  return message.length > MAX_MESSAGE_CHARS
    ? `${message.slice(0, MAX_MESSAGE_CHARS)}…`
    : message;
}

function pushError(source: ReportLogError["source"], raw: string): void {
  const redacted = redactText(raw);
  const message = truncateMessage(
    typeof redacted === "string" ? redacted : String(raw),
  );
  errors.push({ at: Date.now(), source, message });
  if (errors.length > MAX_ERRORS) errors.splice(0, errors.length - MAX_ERRORS);
}

/** `console.error("load failed: %o", err)` the way the console prints it. */
function formatArgs(args: readonly unknown[]): string {
  const rest = [...args];
  const show = (value: unknown): string => {
    if (value instanceof Error) return `${value.name}: ${value.message}`;
    if (typeof value === "string") return value;
    try {
      return JSON.stringify(value) ?? String(value);
    } catch {
      return String(value);
    }
  };
  let message = "";
  if (typeof rest[0] === "string") {
    message = (rest.shift() as string).replace(/%[sdifoOc]/g, (token) =>
      token === "%c"
        ? (rest.shift(), "")
        : rest.length
          ? show(rest.shift())
          : token,
    );
  }
  const tail = rest.map(show).join(" ");
  return [message, tail].filter(Boolean).join(" ");
}

/**
 * Start the report buffer. Idempotent; safe to call on every app boot.
 * SSR-safe: no-ops without `window`. Returns a stop function for tests.
 */
export function installReportBuffer(): () => void {
  if (installed || typeof window === "undefined") return () => {};
  installed = true;
  const cleanups: Array<() => void> = [];

  const onError = (event: ErrorEvent) => {
    if (typeof event.message === "string" && event.message.startsWith("ResizeObserver loop")) return;
    const error = event.error instanceof Error ? event.error : null;
    pushError("uncaught", error ? `${error.name}: ${error.message}` : event.message);
  };
  const onRejection = (event: PromiseRejectionEvent) => {
    pushError("rejection", formatArgs([event.reason]));
  };
  window.addEventListener("error", onError);
  window.addEventListener("unhandledrejection", onRejection);
  cleanups.push(() => {
    window.removeEventListener("error", onError);
    window.removeEventListener("unhandledrejection", onRejection);
  });

  const originalError = console.error;
  const originalWarn = console.warn;
  console.error = (...args: unknown[]) => {
    originalError.apply(console, args);
    pushError("console.error", formatArgs(args));
  };
  console.warn = (...args: unknown[]) => {
    originalWarn.apply(console, args);
    pushError("console.warn", formatArgs(args));
  };
  cleanups.push(() => {
    console.error = originalError;
    console.warn = originalWarn;
  });

  const prevObserver = getApiRequestObserver();
  // The API observer slot is single-owner (dev-recorder claims it in dev).
  // In production no other observer exists, so claiming it here is safe; in
  // dev the toolbar owns it and the report buffer yields API calls rather
  // than evicting the toolbar's recorder.
  if (prevObserver === null) {
    const observer: ApiRequestObserver = {
      onStart: ({ requestId, method, path }) => {
        pending.set(requestId, { method, path: redactPath(path), startedAt: Date.now() });
      },
      onEnd: ({ requestId, status }) => {
        const call = pending.get(requestId);
        pending.delete(requestId);
        if (!call) return;
        apiCalls.push({
          method: call.method,
          path: call.path,
          status,
          duration_ms: Date.now() - call.startedAt,
        });
        if (apiCalls.length > MAX_API_CALLS) apiCalls.splice(0, apiCalls.length - MAX_API_CALLS);
      },
    };
    setApiRequestObserver(observer);
    cleanups.push(() => {
      if (getApiRequestObserver() !== prevObserver) setApiRequestObserver(prevObserver);
    });
  }


  return () => {
    cleanups.forEach((cleanup) => cleanup());
    installed = false;
  };
}

/** Snapshot the buffer for a report submit. Redacted at record time. */
export function collectReportLogs(): ReportLogBuffer {
  return { errors: [...errors], api: [...apiCalls] };
}

/** Clear the buffer (tests; the buffer otherwise lives for the session). */
export function clearReportBuffer(): void {
  errors.length = 0;
  apiCalls.length = 0;
  pending.clear();
}
