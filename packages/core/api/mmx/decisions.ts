import {
  DecisionDetailSchema,
  DecisionResponseReceiptSchema,
  DecisionsPageSchema,
  type DecisionDetail,
  type DecisionResponseReceipt,
  type DecisionsPage,
  type DecisionsParams,
} from "../../decisions/schema";
import type { IssueDecisionRecord } from "../../types";
import { parseWithFallback } from "../schema";
import { IssueDecisionRecordsSchema } from "./schemas";
import type { MmxApiTransport } from "./transport";

export interface MmxDecisionsMethods {
  listDecisions(workspaceId: string, params?: DecisionsParams): Promise<DecisionsPage>;
  getDecisionDetail(workspaceId: string, kind: string, sourceId: string): Promise<DecisionDetail>;
  respondDecision(
    issueId: string,
    body: {
      client_request_id: string;
      expected_issue_revision: number;
      decision: string;
      rationale?: string;
      next_status: string;
    },
  ): Promise<DecisionResponseReceipt>;
  listIssueDecisionRecords(issueId: string): Promise<IssueDecisionRecord[]>;
}

export const mmxDecisionsMethods: MmxDecisionsMethods & ThisType<MmxApiTransport> = {
  async listDecisions(this: MmxApiTransport, workspaceId: string, params: DecisionsParams = {}): Promise<DecisionsPage> {
    const query = new URLSearchParams();
    if (params.state) query.set("state", params.state);
    if (params.project_id) query.set("project_id", params.project_id);
    if (params.cursor) query.set("cursor", params.cursor);
    if (params.limit !== undefined) query.set("limit", String(params.limit));
    const raw = await this.fetch<unknown>(`/api/workspaces/${encodeURIComponent(workspaceId)}/decisions?${query}`);
    const parsed = parseWithFallback<DecisionsPage | null>(raw, DecisionsPageSchema, null, { endpoint: "GET /api/workspaces/:id/decisions" });
    if (!parsed) throw new Error("Invalid Decisions response");
    return parsed;
  },

  async getDecisionDetail(this: MmxApiTransport, workspaceId: string, kind: string, sourceId: string): Promise<DecisionDetail> {
    const raw = await this.fetch<unknown>(`/api/workspaces/${encodeURIComponent(workspaceId)}/decisions/${encodeURIComponent(kind)}/${encodeURIComponent(sourceId)}`);
    const parsed = parseWithFallback<DecisionDetail | null>(raw, DecisionDetailSchema, null, { endpoint: "GET /api/workspaces/:id/decisions/:kind/:sourceId" });
    if (!parsed) throw new Error("Invalid Decision detail response");
    return parsed;
  },

  async respondDecision(
    this: MmxApiTransport,
    issueId: string,
    body: { client_request_id: string; expected_issue_revision: number; decision: string; rationale?: string; next_status: string },
  ): Promise<DecisionResponseReceipt> {
    const raw = await this.fetch<unknown>(`/api/issues/${encodeURIComponent(issueId)}/decision-response`, {
      method: "POST",
      body: JSON.stringify(body),
    });
    const parsed = parseWithFallback<DecisionResponseReceipt | null>(raw, DecisionResponseReceiptSchema, null, { endpoint: "POST /api/issues/:id/decision-response" });
    if (!parsed) throw new Error("Invalid Decision response receipt");
    return parsed;
  },

  async listIssueDecisionRecords(this: MmxApiTransport, issueId: string): Promise<IssueDecisionRecord[]> {
    const raw = await this.fetch<unknown>(`/api/issues/${issueId}/decision-records`);
    return parseWithFallback(raw, IssueDecisionRecordsSchema, [], {
      endpoint: "GET /api/issues/:id/decision-records",
    });
  },
};
