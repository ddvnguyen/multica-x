export const FEEDBACK_KINDS = ["bug", "feature", "general", "praise"] as const;

export type FeedbackKind = (typeof FEEDBACK_KINDS)[number];

/** Report-issue tracer category (M-788 S1). */
export const FEEDBACK_REPORT_TYPES = ["mmx", "workflow", "mcp", "other"] as const;

export type FeedbackReportType = (typeof FEEDBACK_REPORT_TYPES)[number];

/** Optional report severity (M-788 S1). */
export const FEEDBACK_REPORT_SEVERITIES = ["low", "medium", "high", "critical"] as const;

export type FeedbackReportSeverity = (typeof FEEDBACK_REPORT_SEVERITIES)[number];

export interface FeedbackErrorContext {
  name: string;
  message: string;
  stack?: string;
}

export interface DesktopRouteErrorFeedbackContext {
  kind: "desktop_route_error";
  trigger: string;
  error: FeedbackErrorContext;
}

export type FeedbackContext = DesktopRouteErrorFeedbackContext;

export function isFeedbackContext(value: unknown): value is FeedbackContext {
  if (!value || typeof value !== "object") return false;
  const context = value as Record<string, unknown>;
  if (
    context.kind !== "desktop_route_error" ||
    typeof context.trigger !== "string" ||
    !context.error ||
    typeof context.error !== "object"
  ) {
    return false;
  }
  const error = context.error as Record<string, unknown>;
  return (
    typeof error.name === "string" &&
    typeof error.message === "string" &&
    (error.stack === undefined || typeof error.stack === "string")
  );
}

/** The client the report came from, as stored under `metadata.host`. */
export interface FeedbackHostContext {
  host: string;
  version?: string;
  workspace?: string;
  route?: string;
  viewport?: string;
  theme?: string;
}

export interface CreateFeedbackResponse {
  id: string;
  created_at: string;
  issue_id?: string;
  issue_identifier?: string;
  triage_status?: string;
}
