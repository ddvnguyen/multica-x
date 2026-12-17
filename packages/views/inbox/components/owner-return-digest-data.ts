import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import { api, parseWithFallback } from "@multica/core/api";
import {
  AgentPlanSchema,
  AskPlanQuestionCardSchema,
} from "@multica/core/api/schemas";
import type { AgentAnswerDraft } from "@multica/core/issues/agent-question";
import type {
  AgentPlan,
  AskPlanQuestion,
  AskPlanQuestionCard,
} from "@multica/core/issues/ask-plan";
import { issueKeys } from "@multica/core/issues/queries";

/**
 * M-833: the Owner's return digest.
 *
 * The server's `GET /api/workspaces/{id}/owner-return-digest` returns three
 * lists from the same ask/plan tables the issue panel reads: cards still
 * waiting on a person, plans open for review, and cards the timeout applied a
 * default answer to. The card and plan shapes are the ones in
 * `packages/core/issues/ask-plan.ts`; this module only adds the provenance the
 * digest needs to tell an auto-default from a human answer.
 */
export interface DigestCard extends Omit<AskPlanQuestionCard, "timeout_action"> {
  /** Kept as a string so a future timeout policy cannot blank the digest. */
  timeout_action?: string;
  /** `auto_default` is what distinguishes the recent cards from human answers. */
  answered_by_type?: string | null;
  answered_at?: string | null;
  created_at?: string;
}

export interface OwnerReturnDigest {
  wait_cards: DigestCard[];
  open_plans: AgentPlan[];
  auto_default_cards: DigestCard[];
}

export const EMPTY_OWNER_RETURN_DIGEST: OwnerReturnDigest = {
  wait_cards: [],
  open_plans: [],
  auto_default_cards: [],
};

const DIGEST_ENDPOINT = "GET /api/workspaces/{id}/owner-return-digest";

/**
 * The digest read is served from the same store as the issue's ask/plan panel,
 * but a server may still serialise a stored JSONB column as a string (a raw
 * `[]byte` encodes to base64). Decode that once here so every consumer sees
 * the documented array shape, and fill the two fields older cards omit.
 */
function decodeStoredJson(value: unknown): unknown {
  if (typeof value !== "string" || value.length === 0) return value;
  const tryJson = (text: string): unknown => {
    try {
      return JSON.parse(text) as unknown;
    } catch {
      return undefined;
    }
  };
  return tryJson(value) ?? tryJson(atob(value)) ?? value;
}

function normalizeCard(value: unknown): unknown {
  if (!value || typeof value !== "object") return value;
  const card = value as Record<string, unknown>;
  const questions = decodeStoredJson(card.questions);
  const answers = decodeStoredJson(card.answers);
  return {
    ...card,
    questions: Array.isArray(questions)
      ? questions.map((question) =>
          question && typeof question === "object"
            ? {
                multiple: false,
                options: [],
                ...(question as Record<string, unknown>),
              }
            : question,
        )
      : questions,
    answers: Array.isArray(answers)
      ? answers.map((answer) =>
          answer && typeof answer === "object"
            ? {
                selected: [],
                text: "",
                ...(answer as Record<string, unknown>),
              }
            : answer,
        )
      : answers,
  };
}

function normalizePlan(value: unknown): unknown {
  if (!value || typeof value !== "object") return value;
  const plan = value as Record<string, unknown>;
  return {
    ...plan,
    sections: decodeStoredJson(plan.sections),
    submitted_revision: plan.submitted_revision ?? undefined,
  };
}

function normalizeList(value: unknown, normalize: (item: unknown) => unknown): unknown {
  return Array.isArray(value) ? value.map(normalize) : value;
}

/**
 * The public client has no method for this workspace-scoped read yet; `request`
 * is the escape hatch for packages that own their endpoints (as in
 * packages/ee/project-folders/data.ts). It carries the same auth, request id
 * and error handling as a typed client call. Each list is validated with the
 * same lenient schema the ask/plan panel uses, so contract drift leaves an
 * empty section instead of a blank detail or a thrown render.
 */
export const ownerReturnDigestApi = {
  async get(wsId: string, signal?: AbortSignal): Promise<OwnerReturnDigest> {
    const raw = await api.request(
      `/api/workspaces/${encodeURIComponent(wsId)}/owner-return-digest`,
      { signal },
    );
    const body = raw && typeof raw === "object" ? (raw as Record<string, unknown>) : {};
    return {
      wait_cards: parseWithFallback<DigestCard[]>(
        normalizeList(body.wait_cards, normalizeCard),
        AskPlanQuestionCardSchema.array(),
        [],
        { endpoint: DIGEST_ENDPOINT },
      ),
      open_plans: parseWithFallback<AgentPlan[]>(
        normalizeList(body.open_plans, normalizePlan),
        AgentPlanSchema.array(),
        [],
        { endpoint: DIGEST_ENDPOINT },
      ),
      auto_default_cards: parseWithFallback<DigestCard[]>(
        normalizeList(body.auto_default_cards, normalizeCard),
        AskPlanQuestionCardSchema.array(),
        [],
        { endpoint: DIGEST_ENDPOINT },
      ),
    };
  },
  // Confirm and reopen are registered workspace-scoped (see router.go), so the
  // URL carries the workspace id like every other card action.
  async act(
    wsId: string,
    cardId: string,
    action: "confirm-auto-default" | "reopen",
  ): Promise<void> {
    await api.request(
      `/api/workspaces/${encodeURIComponent(wsId)}/question-cards/${encodeURIComponent(cardId)}/${action}`,
      { method: "POST" },
    );
  },
};

export const ownerReturnDigestKeys = {
  all: (wsId: string) => ["inbox", wsId, "owner-return-digest"] as const,
};

export function ownerReturnDigestOptions(wsId: string) {
  return queryOptions({
    queryKey: ownerReturnDigestKeys.all(wsId),
    queryFn: ({ signal }) => ownerReturnDigestApi.get(wsId, signal),
    enabled: wsId.length > 0,
  });
}

export type DigestAction = "confirm-auto-default" | "reopen";

/**
 * Confirming and reopening are owner-only on the server and compare-and-set on
 * the card, so a second action on a settled card answers 409. Both writes
 * refresh the digest (the card leaves its list either way), the ask-plan read
 * of that issue (the card's status changed), and the issue itself (confirm
 * records a decision and a system comment).
 */
export function useOwnerReturnDigestAction(wsId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({
      cardId,
      action,
    }: {
      cardId: string;
      issueId: string;
      action: DigestAction;
    }) => ownerReturnDigestApi.act(wsId, cardId, action),
    onSettled: (_result, _error, { issueId }) => {
      void qc.invalidateQueries({ queryKey: ownerReturnDigestKeys.all(wsId) });
      if (issueId) {
        void qc.invalidateQueries({ queryKey: issueKeys.askPlan(wsId, issueId) });
        void qc.invalidateQueries({ queryKey: issueKeys.detail(wsId, issueId) });
      }
    },
  });
}

/** The selected options (and any free text) a timeout applied to one question. */
export function chosenDefaultAnswer(
  question: AskPlanQuestion,
  answer: AgentAnswerDraft | undefined,
): string {
  if (!answer) return "";
  const labels = (answer.selected ?? [])
    .map((index) => question.options[index]?.label?.trim())
    .filter((label): label is string => !!label);
  const text = (answer.text ?? "").trim();
  if (labels.length === 0) return text;
  return text ? `${labels.join(", ")} — ${text}` : labels.join(", ");
}
