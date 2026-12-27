"use client";

import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { useWorkspaceId } from "@multica/core/hooks";
import { useAnswerQuestionCard } from "@multica/core/issues/mutations";
import { useAskDraftStore } from "@multica/core/issues/stores/ask-draft-store";
import type { AgentAnswerDraft } from "@multica/core/issues/agent-question";
import { issueAskPlanOptions, issueTimelineOptions } from "@multica/core/issues/queries";
import {
  cardQuestionsToAgentQuestions,
  draftsToCardAnswers,
  hasAskPlanState,
  type AskPlanQuestionCard,
} from "@multica/core/issues/ask-plan";
import { useT } from "../../i18n";
import { A2uiActionProvider } from "../../rich-content/a2ui/action-context";
import { AgentQuestionCard } from "./mmx/mmx-question-card";
import { askAnswersFromA2uiAction } from "./a2ui-issue-actions";
import { PlanReviewPanel } from "./plan-review-panel";

/**
 * The issue's open ask/plan state, rendered where the member already reads
 * the issue (M-120, extended by M-275).
 *
 * S1-A1 parks a run on a question card or a submitted plan, and neither state
 * has a transcript row of its own — the card and the plan are their own tables
 * — so nothing on the timeline can show them. This panel is that surface: it
 * reads `GET /issues/{id}/ask-plan` once and renders whatever is open.
 *
 * It sits above the Activity section on the issue page, which is also the
 * Inbox detail pane (the pane renders `IssueDetail`), so both entry points —
 * board and inbox notification — land on the same card. Epically that is the
 * rule the S1-G mapping already set: the card is the fork's issue timeline,
 * not a new surface.
 */
export function AskPlanPanel({ issueId }: { issueId: string }) {
  const wsId = useWorkspaceId();
  const { data } = useQuery(issueAskPlanOptions(wsId, issueId));
  const answer = useAnswerQuestionCard(issueId);
  const { data: timeline } = useQuery(issueTimelineOptions(issueId));
  // The server closed a card (answered, withdrawn, cancelled, expired): its
  // draft is spent. Prune on every re-read so a stale draft can never answer
  // a card that is already gone — or reappear for a card id the server
  // reuses. Scoped to this issue (`pruneToOpen` keeps every other issue's
  // drafts and all transcript keys): opening B never wipes A's form.
  // Keyed on the read object itself: a new fetch carries a new reference, and
  // the open set is derived from that same read, so there is nothing else to
  // depend on.
  useEffect(() => {
    if (data === undefined) return;
    useAskDraftStore.getState().pruneToOpen(
      issueId,
      new Set([
        ...data.question_cards.map((card) => card.id),
        ...(data.plan ? [data.plan.id] : []),
      ]),
    );
  }, [data, issueId]);
  const threadIds = new Set((timeline ?? []).map((entry) => entry.id));

  // Reading `undefined` (still loading) and the empty state the same way keeps
  // the panel out of the DOM until there is something to act on.
  if (!hasAskPlanState(data)) return null;

  // A card parked by a run that answered a comment renders inside that
  // comment's thread (ThreadAskCards); only the cards with no trigger comment,
  // or whose comment is not on the timeline, stay here.
  const cards = (data?.question_cards ?? []).filter(
    (card) => !card.trigger_comment_id || !threadIds.has(card.trigger_comment_id),
  );
  const plan = data?.plan ?? null;

  if (cards.length === 0 && plan === null) return null;

  return (
    <div className="space-y-4" data-testid="ask-plan-panel">
      {cards.map((card) => (
        <AskPlanQuestionForm
          key={card.id}
          card={card}
          onAnswer={(variables) => answer.mutateAsync(variables)}
        />
      ))}
      {plan !== null && <PlanReviewPanel key={plan.id} plan={plan} issueId={issueId} />}
    </div>
  );
}

/**
 * The open question cards whose run was triggered by `commentId`, rendered
 * inside that comment's thread (M-285). Same form and same answer mutation as
 * the panel, so answering here or from Decisions answers the one card.
 */
export function ThreadAskCards({ issueId, commentId }: { issueId: string; commentId: string }) {
  const wsId = useWorkspaceId();
  const { data } = useQuery(issueAskPlanOptions(wsId, issueId));
  const answer = useAnswerQuestionCard(issueId);
  const cards = (data?.question_cards ?? []).filter((card) => card.trigger_comment_id === commentId);
  if (cards.length === 0) return null;
  return (
    <div className="space-y-4 py-2" data-testid="thread-ask-cards">
      {cards.map((card) => (
        <AskPlanQuestionForm key={card.id} card={card} onAnswer={(variables) => answer.mutateAsync(variables)} />
      ))}
    </div>
  );
}

/**
 * One open question card, through the shared form.
 *
 * `onAnswer` is the mutation itself so a failure rejects: the card awaits it,
 * marks its own error with the server's message, and the mutation's `onSuccess`
 * is what drops the card from the panel by invalidating the ask-plan read.
 *
 * Exported because the Decisions page (M-211) answers the same card from a
 * different surface — the form, its readiness rule and its error handling are
 * the card table's contract, not the issue page's.
 */
export function AskPlanQuestionForm({
  card,
  onAnswer,
}: {
  card: AskPlanQuestionCard;
  onAnswer: (variables: {
    cardId: string;
    answers: readonly AgentAnswerDraft[];
  }) => Promise<unknown>;
}) {
  const questions = cardQuestionsToAgentQuestions(card);
  const { t: tMoct } = useT("moct");
  const autoApproveAt =
    card.timeout_action === "auto_approve" && card.auto_approve_at
      ? new Date(card.auto_approve_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
      : null;

  return (
    <div>
      {card.context !== null && card.context !== undefined && card.context !== "" && (
        <p className="mb-1 text-caption text-muted-foreground">{card.context}</p>
      )}
      <A2uiActionProvider
        onAction={(action) => {
          // Only `answer-ask` on an open card answers; other actions are inert.
          const answers = askAnswersFromA2uiAction(action);
          if (answers === null) return;
          void onAnswer({
            cardId: card.id,
            answers: draftsToCardAnswers(answers),
          }).catch(() => undefined);
        }}
      >
        <AgentQuestionCard
          issueId={card.issue_id}
          taskId={card.task_id}
          questions={questions}
          draftKey={`ask:${card.id}`}
          submit={async (drafts) => {
            await onAnswer({ cardId: card.id, answers: draftsToCardAnswers(drafts) });
          }}
        />
      </A2uiActionProvider>
      {autoApproveAt !== null ? (
        <p className="mt-1 text-micro text-muted-foreground">
          {tMoct(($) => $.issues.agent_question.auto_approve_hint, { time: autoApproveAt })}
        </p>
      ) : (
        <p className="mt-1 text-micro text-muted-foreground">
          {tMoct(($) => $.issues.agent_question.wait_hint)}
        </p>
      )}
    </div>
  );
}
