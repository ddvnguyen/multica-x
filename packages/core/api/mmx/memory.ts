import type {
  MemoryCompareChoice,
  MemoryCompareMark,
  TaskInsightsResponse,
  TaskMemoryReport,
  WorkspaceMemoryComparison,
} from "../../types";
import { parseWithFallback } from "../schema";
import { TaskInsightsResponseSchema } from "../schemas";
import {
  MemoryCompareMarkSchema,
  TaskMemoryReportSchema,
  WorkspaceMemoryComparisonSchema,
} from "./schemas";
import { workspaceIdHeader, type MmxApiTransport } from "./transport";

export interface MmxMemoryMethods {
  getTaskInsights(taskId: string): Promise<TaskInsightsResponse>;
  getIssueTaskMemoryReport(issueId: string, taskId: string): Promise<TaskMemoryReport>;
  setIssueTaskMemoryMark(
    issueId: string,
    taskId: string,
    choice: MemoryCompareChoice,
    workspaceId: string,
  ): Promise<MemoryCompareMark>;
  getWorkspaceMemoryComparison(workspaceId: string): Promise<WorkspaceMemoryComparison>;
}

export const mmxMemoryMethods: MmxMemoryMethods & ThisType<MmxApiTransport> = {
  async getTaskInsights(this: MmxApiTransport, taskId: string): Promise<TaskInsightsResponse> {
    const raw = await this.fetch<unknown>(`/api/tasks/${taskId}/insights`);
    return parseWithFallback<TaskInsightsResponse>(
      raw,
      TaskInsightsResponseSchema,
      {
        fidelity: "tier1_estimated",
        telemetry: [],
        summary: {
          total_steps: 0,
          total_input_tokens: 0,
          total_output_tokens: 0,
          total_cache_read_tokens: 0,
          total_cache_write_tokens: 0,
          max_context_tokens: 0,
          models_used: [],
          compaction_count: 0,
        },
      },
      { endpoint: "GET /api/tasks/:id/insights" },
    );
  },

  async getIssueTaskMemoryReport(
    this: MmxApiTransport,
    issueId: string,
    taskId: string,
  ): Promise<TaskMemoryReport> {
    const raw = await this.fetch<unknown>(
      `/api/issues/${issueId}/tasks/${taskId}/memory-report`,
    );
    return parseWithFallback<TaskMemoryReport>(
      raw,
      TaskMemoryReportSchema,
      {
        task_id: taskId,
        workspace_id: "",
        memory: null,
      },
      { endpoint: "GET /api/issues/:id/tasks/:taskId/memory-report" },
    );
  },

  /**
   * M-616: record which memory block this run's reader found more useful.
   * Members and agents can both vote; the server re-reads the run's own
   * measurements rather than trusting any numbers sent here.
   *
   * The workspace must be explicit: authHeaders() stamps the ambient route
   * slug, which another tab can change between rendering the panel and this
   * POST. Without a scope the server answers "workspace_id is required" and
   * the vote never lands (M-625).
   */
  async setIssueTaskMemoryMark(
    this: MmxApiTransport,
    issueId: string,
    taskId: string,
    choice: MemoryCompareChoice,
    workspaceId: string,
  ): Promise<MemoryCompareMark> {
    const raw = await this.fetch<unknown>(
      `/api/issues/${issueId}/tasks/${taskId}/memory-mark`,
      {
        method: "POST",
        body: JSON.stringify({ choice }),
        headers: workspaceIdHeader(workspaceId),
      },
    );
    return parseWithFallback<MemoryCompareMark>(
      raw,
      MemoryCompareMarkSchema,
      {
        task_id: taskId,
        choice,
        marked_by_type: "",
        primary_bytes: 0,
        primary_latency_ms: 0,
        shadow_bytes: 0,
        shadow_latency_ms: 0,
        marked_at: "",
      },
      { endpoint: "POST /api/issues/:id/tasks/:taskId/memory-mark" },
    );
  },

  async getWorkspaceMemoryComparison(
    this: MmxApiTransport,
    workspaceId: string,
  ): Promise<WorkspaceMemoryComparison> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/memory-comparison`,
    );
    return parseWithFallback<WorkspaceMemoryComparison>(
      raw,
      WorkspaceMemoryComparisonSchema,
      {
        workspace_id: workspaceId,
        marked: 0,
        votes: { moct: 0, powercontext: 0, neither: 0 },
        preference_pct: { moct: 0, powercontext: 0, neither: 0 },
        backends: [],
      },
      { endpoint: "GET /api/workspaces/:id/memory-comparison" },
    );
  },
};
