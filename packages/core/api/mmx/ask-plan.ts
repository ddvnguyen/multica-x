import type { AgentAnswerDraft } from "../../issues/agent-question";
import {
  EMPTY_AGENT_PLAN,
  EMPTY_ISSUE_ASK_PLAN,
  type AgentPlan,
  type AskPlanQuestionCard,
  type IssueAskPlan,
  type PlanComment,
  type PlanCommentBody,
  type PlanRevisionRead,
  type PlanSectionVersion,
  type PlanSectionWriteBody,
  type PlanVerdictBody,
} from "../../issues/ask-plan";
import type { Comment, Question } from "../../types";
import { parseWithFallback } from "../schema";
import {
  AgentPlanSchema,
  IssueAskPlanSchema,
  PlanRevisionReadSchema,
  PlanSectionHistorySchema,
  QuestionListSchema,
  QuestionSchema,
} from "./schemas";
import type { MmxApiTransport } from "./transport";

export interface MmxAskPlanMethods {
  listIssueQuestions(issueId: string, status?: "open" | "answered" | "expired"): Promise<Question[]>;
  answerQuestion(questionId: string, answer: string): Promise<Question>;
  createTaskSupplement(
    issueId: string,
    taskId: string,
    content: string,
    clientRequestId: string,
    mode?: "steer" | "queue",
  ): Promise<Comment>;
  answerNativeQuestion(
    issueId: string,
    taskId: string,
    questionSeq: number,
    content: string,
    clientRequestId: string,
  ): Promise<Comment>;
  getIssueAskPlan(workspaceId: string, issueId: string): Promise<IssueAskPlan>;
  answerQuestionCard(
    workspaceId: string,
    cardId: string,
    answers: readonly AgentAnswerDraft[],
  ): Promise<{ card: AskPlanQuestionCard; resume_task: string }>;
  reviewPlan(
    workspaceId: string,
    planId: string,
    verdict: PlanVerdictBody,
  ): Promise<{ plan: AgentPlan; resume_task: string }>;
  addPlanComment(
    workspaceId: string,
    planId: string,
    comment: PlanCommentBody,
  ): Promise<{ comment: PlanComment }>;
  resolvePlanComment(
    workspaceId: string,
    planId: string,
    commentId: string,
  ): Promise<{ comment: PlanComment }>;
  writePlanSection(
    workspaceId: string,
    planId: string,
    sectionId: string,
    body: PlanSectionWriteBody,
  ): Promise<AgentPlan>;
  listPlanSectionVersions(
    workspaceId: string,
    planId: string,
    sectionId: string,
  ): Promise<{ section_id: string; revision: number; versions: PlanSectionVersion[] }>;
  getPlanRevision(
    workspaceId: string,
    planId: string,
    revision: number,
  ): Promise<PlanRevisionRead>;
}

export const mmxAskPlanMethods: MmxAskPlanMethods & ThisType<MmxApiTransport> = {
  /**
   * Questions asked on an issue. Defaults to the open ones: the card exists to
   * unblock a waiting run, and a settled question has nothing to answer.
   */
  async listIssueQuestions(this: MmxApiTransport, issueId: string, status?: "open" | "answered" | "expired"): Promise<Question[]> {
    const query = status ? `?status=${status}` : "";
    const raw = await this.fetch<unknown>(`/api/issues/${issueId}/questions${query}`);
    return parseWithFallback<Question[]>(raw, QuestionListSchema, [], {
      endpoint: "GET /api/issues/:id/questions",
    });
  },

  /**
   * Answers one question. The answer is the option label, the comma-joined
   * labels of a multi-select question, or free text — one string, because that
   * is how the waiting tool reads it.
   */
  async answerQuestion(this: MmxApiTransport, questionId: string, answer: string): Promise<Question> {
    const raw = await this.fetch<unknown>(`/api/questions/${questionId}/answer`, {
      method: "POST",
      body: JSON.stringify({ answer }),
    });
    const question = parseWithFallback<Question | null>(raw, QuestionSchema, null, {
      endpoint: "POST /api/questions/:id/answer",
    });
    if (!question) throw new Error("Invalid question answer response");
    return question;
  },

  /**
   * Add one message to one exact running turn.
   *
   * Unlike a comment this needs no mention or assignee to route it: the turn
   * is named, so the server binds the comment to it and the daemon delivers it
   * as additional input. That is what a parked question is answered with — a
   * reply that has to reach the turn that asked, not start another one.
   */
  async createTaskSupplement(
    this: MmxApiTransport,
    issueId: string,
    taskId: string,
    content: string,
    clientRequestId: string,
    mode?: "steer" | "queue",
  ): Promise<Comment> {
    return this.fetch(`/api/issues/${issueId}/tasks/${taskId}/supplements`, {
      method: "POST",
      body: JSON.stringify({
        content,
        client_request_id: clientRequestId,
        ...(mode ? { mode } : {}),
      }),
    });
  },

  /**
   * Answer one native ask by the exact transcript sequence it asked at.
   *
   * The supplement endpoint above takes any message for a run; this one names
   * the question, so the server can refuse a stale tab or a second window
   * instead of steering a second answer into a turn that moved on. The reply
   * is the answer comment, receipt included, exactly like a supplement's.
   */
  async answerNativeQuestion(
    this: MmxApiTransport,
    issueId: string,
    taskId: string,
    questionSeq: number,
    content: string,
    clientRequestId: string,
  ): Promise<Comment> {
    return this.fetch(`/api/issues/${issueId}/tasks/${taskId}/question-answers`, {
      method: "POST",
      body: JSON.stringify({ question_seq: questionSeq, content, client_request_id: clientRequestId }),
    });
  },

  // S1-A1 (M-118) ask/plan — the island's side of a parked exchange (M-120).
  // All three are workspace-scoped human routes: the server gates the two
  // writes behind RequireHumanActor, so a task token can never answer its own
  // card or verdict its own plan.
  async getIssueAskPlan(this: MmxApiTransport, workspaceId: string, issueId: string): Promise<IssueAskPlan> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/issues/${issueId}/ask-plan`,
    );
    return parseWithFallback(raw, IssueAskPlanSchema, EMPTY_ISSUE_ASK_PLAN, {
      endpoint: "GET /api/workspaces/{id}/issues/{id}/ask-plan",
    });
  },

  // One answer per question, in question order; the server answers 409
  // `card_closed` / `run_already_queued`, which the panel surfaces as the
  // ApiError message rather than a toast.
  async answerQuestionCard(
    this: MmxApiTransport,
    workspaceId: string,
    cardId: string,
    answers: readonly AgentAnswerDraft[],
  ): Promise<{ card: AskPlanQuestionCard; resume_task: string }> {
    return this.fetch(`/api/workspaces/${workspaceId}/question-cards/${cardId}/answer`, {
      method: "POST",
      body: JSON.stringify({ answers }),
    });
  },

  async reviewPlan(
    this: MmxApiTransport,
    workspaceId: string,
    planId: string,
    verdict: PlanVerdictBody,
  ): Promise<{ plan: AgentPlan; resume_task: string }> {
    return this.fetch(`/api/workspaces/${workspaceId}/plans/${planId}/verdict`, {
      method: "POST",
      body: JSON.stringify(verdict),
    });
  },

  // M-275: the plan page's passage comments, resolve, section edit and
  // section history. Commenting, resolving and editing are human-only on the
  // server (RequireHumanActor); every write is fenced by the plan revision the
  // page rendered, and a stale fence answers 409 `stale_plan_revision` with
  // the current revision so the caller can re-read instead of retrying blind.
  async addPlanComment(
    this: MmxApiTransport,
    workspaceId: string,
    planId: string,
    comment: PlanCommentBody,
  ): Promise<{ comment: PlanComment }> {
    return this.fetch(`/api/workspaces/${workspaceId}/plans/${planId}/comments`, {
      method: "POST",
      body: JSON.stringify(comment),
    });
  },

  async resolvePlanComment(
    this: MmxApiTransport,
    workspaceId: string,
    planId: string,
    commentId: string,
  ): Promise<{ comment: PlanComment }> {
    return this.fetch(
      `/api/workspaces/${workspaceId}/plans/${planId}/comments/${commentId}/resolve`,
      { method: "POST" },
    );
  },

  async writePlanSection(
    this: MmxApiTransport,
    workspaceId: string,
    planId: string,
    sectionId: string,
    body: PlanSectionWriteBody,
  ): Promise<AgentPlan> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/plans/${planId}/sections/${encodeURIComponent(sectionId)}`,
      { method: "PUT", body: JSON.stringify(body) },
    );
    return parseWithFallback(raw, AgentPlanSchema, EMPTY_AGENT_PLAN, {
      endpoint: "PUT /api/workspaces/{id}/plans/{id}/sections/{id}",
    });
  },

  async listPlanSectionVersions(
    this: MmxApiTransport,
    workspaceId: string,
    planId: string,
    sectionId: string,
  ): Promise<{ section_id: string; revision: number; versions: PlanSectionVersion[] }> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/plans/${planId}/sections/${encodeURIComponent(sectionId)}/history`,
    );
    return parseWithFallback(
      raw,
      PlanSectionHistorySchema,
      { section_id: sectionId, revision: 0, versions: [] },
      { endpoint: "GET /api/workspaces/{id}/plans/{id}/sections/{id}/history" },
    );
  },

  // M-348: one older plan revision, read-only. A 404 (unknown revision)
  // throws through so the panel can report it instead of rendering blind.
  async getPlanRevision(
    this: MmxApiTransport,
    workspaceId: string,
    planId: string,
    revision: number,
  ): Promise<PlanRevisionRead> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/plans/${planId}/revisions/${revision}`,
    );
    return parseWithFallback(
      raw,
      PlanRevisionReadSchema,
      { plan_id: planId, revision, current: 0, status: "", sections: [] },
      { endpoint: "GET /api/workspaces/{id}/plans/{id}/revisions/{revision}" },
    );
  },
};
