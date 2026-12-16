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

/** A report's lifecycle in the triage queue (M-843). */
export const FEEDBACK_QUEUE_STATUSES = ["new", "triaged", "dismissed"] as const;

export type FeedbackQueueStatus = (typeof FEEDBACK_QUEUE_STATUSES)[number];

/** One row of the Reports queue (M-905). */
export interface FeedbackQueueItem {
  id: string;
  user_id: string;
  workspace_id?: string;
  message: string;
  type?: FeedbackReportType;
  severity?: FeedbackReportSeverity;
  status: FeedbackQueueStatus | string;
  created_at: string;
  has_screenshot: boolean;
  issue_id?: string;
  issue_identifier?: string;
  issue_status?: string;
  issue_assignee_id?: string;
  issue_assignee_type?: "agent" | "member" | "user";
  /** Slug of the workspace the linked card lives in (the triage target). */
  issue_workspace_slug?: string;
  host?: FeedbackHostContext;
}

export interface FeedbackQueuePage {
  items: FeedbackQueueItem[];
  next_cursor?: string | null;
}

/** The full report behind a queue row. */
export interface FeedbackReportDetail {
  id: string;
  user_id: string;
  workspace_id?: string;
  message: string;
  metadata: Record<string, unknown>;
  type?: FeedbackReportType;
  severity?: FeedbackReportSeverity;
  status: FeedbackQueueStatus | string;
  created_at: string;
  triaged_at?: string;
  has_screenshot: boolean;
  screenshot_url?: string;
  issue_id?: string;
  issue_identifier?: string;
  issue_workspace_slug?: string;
}

/** Workspace settings for feedback triage (`workspace.settings.feedback_triage`). */
export interface FeedbackTriageSettings {
  enabled: boolean;
  default_project_id: string;
  routes_by_type: Record<string, string>;
  triager_type: "agent" | "user" | string;
  triager_id: string;
  triage_status: string;
  /** Empty routes everything into this (the reporter's) workspace. */
  target_workspace_id: string;
}

export interface FeedbackTriageSettingsResponse {
  feedback_triage: Partial<FeedbackTriageSettings>;
  /** False for members who may read but not change the routing. */
  editable: boolean;
}

export interface PatchFeedbackRequest {
  action: "dismiss" | "mark_triaged" | "file_card" | "link_issue";
  issue_id?: string;
}

export interface PatchFeedbackResponse {
  id: string;
  issue_id?: string;
  issue_identifier?: string;
  triage_status?: string;
  status?: string;
}

export interface CreateFeedbackResponse {
  id: string;
  created_at: string;
  issue_id?: string;
  issue_identifier?: string;
  triage_status?: string;
}
