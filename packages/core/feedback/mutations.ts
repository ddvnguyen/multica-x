import { useMutation } from "@tanstack/react-query";
import { api } from "../api";
import type {
  FeedbackContext,
  FeedbackKind,
  FeedbackReportSeverity,
  FeedbackReportType,
} from "./types";
import type { HostContextPayload } from "./host";
import type { ReportLogBuffer } from "./report-buffer";

export interface CreateFeedbackInput {
  message: string;
  url?: string;
  workspace_id?: string;
  kind?: FeedbackKind;
  context?: FeedbackContext;
  type?: FeedbackReportType;
  severity?: FeedbackReportSeverity;
  host?: HostContextPayload;
  client_logs?: ReportLogBuffer;
  screenshot?: Blob | null;
}

export function useCreateFeedback() {
  return useMutation({
    mutationFn: (input: CreateFeedbackInput) => api.createFeedback(input),
  });
}
