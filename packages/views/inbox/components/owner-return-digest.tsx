"use client";

import { useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@multica/core/api";
import { issueRouteRef, useWorkspacePaths } from "@multica/core/paths";
import type { AgentPlan, AskPlanQuestion } from "@multica/core/issues/ask-plan";
import { Button } from "@multica/ui/components/ui/button";
import { Skeleton } from "@multica/ui/components/ui/skeleton";
import { cn } from "@multica/ui/lib/utils";
import { AlertCircle, Check, Loader2, RotateCcw } from "@multica/ui/icons";
import { toast } from "sonner";
import { AppLink } from "../../navigation";
import { useT, useTimeAgo } from "../../i18n";
import {
  chosenDefaultAnswer,
  EMPTY_OWNER_RETURN_DIGEST,
  ownerReturnDigestOptions,
  useOwnerReturnDigestAction,
  type DigestCard,
} from "./owner-return-digest-data";

/** The card's stored prompts; a legacy card with no usable text is still linked. */
function prompts(card: DigestCard): string[] {
  return card.questions
    .map((question) => (question.prompt ?? "").trim())
    .filter((prompt) => prompt.length > 0);
}

function IssueLink({
  issueId,
  className,
  children,
}: {
  issueId: string;
  className?: string;
  children: ReactNode;
}) {
  const wsPaths = useWorkspacePaths();
  if (!issueId) return <span className={className}>{children}</span>;
  return (
    <AppLink
      href={wsPaths.issueDetail(issueRouteRef({ id: issueId, identifier: null }))}
      className={cn("underline-offset-2 hover:underline", className)}
    >
      {children}
    </AppLink>
  );
}

function QuestionList({
  questions,
  answers,
  showAnswer,
  issueId,
}: {
  questions: readonly AskPlanQuestion[];
  answers: readonly { selected: readonly number[]; text: string }[] | undefined;
  showAnswer: boolean;
  /** When set, each prompt links to the issue it was asked on. */
  issueId?: string;
}) {
  const { t: tMoct } = useT("moct");
  if (questions.length === 0) {
    return (
      <p className="mt-1 text-body text-muted-foreground">
        {tMoct(($) => $.inbox.digest.untitled_question)}
      </p>
    );
  }
  return (
    <ul className="mt-1 space-y-1.5">
      {questions.map((question, index) => {
        const answer = showAnswer ? chosenDefaultAnswer(question, answers?.[index]) : "";
        return (
          <li key={index} className="text-body text-foreground">
            {questions.length > 1 && (
              <span className="mr-1.5 text-muted-foreground">{index + 1}.</span>
            )}
            {issueId ? (
              <IssueLink issueId={issueId} className="text-foreground">
                {question.prompt?.trim() || tMoct(($) => $.inbox.digest.untitled_question)}
              </IssueLink>
            ) : (
              question.prompt?.trim() || tMoct(($) => $.inbox.digest.untitled_question)
            )}
            {showAnswer && (
              <span className="mt-0.5 block text-caption text-muted-foreground">
                {tMoct(($) => $.inbox.digest.chosen_answer)}: {answer || tMoct(($) => $.inbox.digest.answer_none)}
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
}

function WaitCard({ card }: { card: DigestCard }) {
  return (
    <li
      data-testid="digest-wait-card"
      className="min-w-0 rounded-md border border-border bg-muted/30 px-3 py-2.5"
    >
      <QuestionList
        questions={card.questions}
        answers={card.answers}
        showAnswer={false}
        issueId={card.issue_id}
      />
      {card.context && (
        <p className="mt-1 whitespace-pre-wrap text-caption text-muted-foreground">
          {card.context}
        </p>
      )}
    </li>
  );
}

function OpenPlan({ plan }: { plan: AgentPlan }) {
  const { t: tMoct } = useT("moct");
  return (
    <li
      data-testid="digest-open-plan"
      className="min-w-0 rounded-md border border-border bg-muted/30 px-3 py-2.5"
    >
      <IssueLink
        issueId={plan.issue_id}
        className="text-body font-medium text-foreground"
      >
        {plan.title || tMoct(($) => $.inbox.digest.untitled_plan)}
      </IssueLink>
      {plan.sections.length > 0 && (
        <p className="mt-1 text-caption text-muted-foreground">
          {plan.sections.map((section) => section.heading).filter(Boolean).join(" · ")}
        </p>
      )}
    </li>
  );
}

type Settled = "confirmed" | "reopened" | null;

function AutoDefaultCard({
  card,
  workspaceId,
}: {
  card: DigestCard;
  workspaceId: string;
}) {
  const { t: tMoct } = useT("moct");
  const timeAgo = useTimeAgo();
  const mutation = useOwnerReturnDigestAction(workspaceId);
  const [settled, setSettled] = useState<Settled>(null);
  const [error, setError] = useState<string | null>(null);

  const run = (action: "confirm-auto-default" | "reopen") => {
    if (settled || mutation.isPending) return;
    setError(null);
    void mutation
      .mutateAsync({ cardId: card.id, issueId: card.issue_id, action })
      .then(() => {
        setSettled(action === "confirm-auto-default" ? "confirmed" : "reopened");
        toast.success(
          action === "confirm-auto-default"
            ? tMoct(($) => $.inbox.digest.confirmed)
            : tMoct(($) => $.inbox.digest.reopened),
        );
      })
      .catch((cause: unknown) => {
        const message =
          cause instanceof ApiError && cause.status === 409
            ? tMoct(($) => $.inbox.digest.stale_card)
            : cause instanceof Error && cause.message
              ? cause.message
              : tMoct(($) => $.inbox.digest.action_failed);
        setError(message);
        toast.error(message);
      });
  };

  return (
    <li
      data-testid="digest-auto-default-card"
      className="min-w-0 rounded-md border border-border bg-muted/30 px-3 py-2.5"
    >
      <div className="flex flex-wrap items-baseline justify-between gap-x-3">
        <IssueLink
          issueId={card.issue_id}
          className="text-body font-medium text-foreground"
        >
          {prompts(card)[0] ?? tMoct(($) => $.inbox.digest.untitled_question)}
        </IssueLink>
        {card.answered_at && (
          <span className="text-caption text-muted-foreground">
            {tMoct(($) => $.inbox.digest.auto_answered)} {timeAgo(card.answered_at)}
          </span>
        )}
      </div>
      <QuestionList questions={card.questions} answers={card.answers} showAnswer />
      {settled ? (
        <p className="mt-2 flex items-center gap-1.5 text-caption text-success" role="status">
          <Check aria-hidden className="size-3.5" />
          {settled === "confirmed" ? tMoct(($) => $.inbox.digest.confirmed) : tMoct(($) => $.inbox.digest.reopened)}
        </p>
      ) : (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          {error !== null && (
            <span role="alert" className="mr-auto text-caption text-destructive">
              {error}
            </span>
          )}
          <Button
            size="xs"
            variant="outline"
            data-testid="digest-confirm"
            disabled={mutation.isPending}
            onClick={() => run("confirm-auto-default")}
          >
            {mutation.isPending && <Loader2 className="animate-spin motion-reduce:animate-none" />}
            <Check aria-hidden className="size-3.5" />
            {tMoct(($) => $.inbox.digest.confirm)}
          </Button>
          <Button
            size="xs"
            variant="outline"
            data-testid="digest-reopen"
            disabled={mutation.isPending}
            onClick={() => run("reopen")}
          >
            <RotateCcw aria-hidden className="size-3.5" />
            {tMoct(($) => $.inbox.digest.reopen)}
          </Button>
        </div>
      )}
    </li>
  );
}

function DigestSection({
  title,
  empty,
  testId,
  children,
}: {
  title: string;
  empty: string;
  testId: string;
  children: ReactNode[];
}) {
  return (
    <section aria-label={title} data-testid={testId} className="min-w-0">
      <h3 className="text-body font-semibold text-foreground">{title}</h3>
      {children.length === 0 ? (
        <p className="mt-1 text-body text-muted-foreground">{empty}</p>
      ) : (
        <ul className="mt-2 space-y-2">{children}</ul>
      )}
    </section>
  );
}

/**
 * The digest detail for an `owner_return_digest` inbox notification.
 *
 * Mounted only while that notification is open, so the read is made on every
 * opening (React Query's default staleness) and both actions invalidate it:
 * confirming removes the card from the auto-default list, reopening returns it
 * to the pending-waits list.
 */
export function OwnerReturnDigest({ workspaceId }: { workspaceId: string }) {
  const { t: tMoct } = useT("moct");
  const query = useQuery(ownerReturnDigestOptions(workspaceId));
  const digest = query.data ?? EMPTY_OWNER_RETURN_DIGEST;

  if (query.isPending) {
    return (
      <div data-testid="digest-loading" role="status" className="mt-4 space-y-3">
        <Skeleton className="h-4 w-40" />
        <Skeleton className="h-16 w-full" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <div data-testid="digest-error" role="alert" className="mt-4 min-w-0 rounded-md border border-destructive/40 bg-destructive/5 px-3 py-2.5">
        <p className="flex items-center gap-1.5 text-body text-destructive">
          <AlertCircle aria-hidden className="size-4" />
          {tMoct(($) => $.inbox.digest.load_failed)}
        </p>
        <Button
          size="xs"
          variant="outline"
          className="mt-2"
          disabled={query.isFetching}
          onClick={() => void query.refetch()}
        >
          {tMoct(($) => $.inbox.digest.retry)}
        </Button>
      </div>
    );
  }

  const empty =
    digest.wait_cards.length === 0 &&
    digest.open_plans.length === 0 &&
    digest.auto_default_cards.length === 0;

  return (
    <div data-testid="owner-return-digest" className="mt-4 space-y-6">
      {empty && <p className="text-body text-muted-foreground">{tMoct(($) => $.inbox.digest.empty)}</p>}
      <DigestSection
        title={tMoct(($) => $.inbox.digest.pending_waits)}
        empty={tMoct(($) => $.inbox.digest.pending_waits_empty)}
        testId="digest-pending-waits"
      >
        {digest.wait_cards.map((card) => <WaitCard key={card.id} card={card} />)}
      </DigestSection>
      <DigestSection
        title={tMoct(($) => $.inbox.digest.open_plans)}
        empty={tMoct(($) => $.inbox.digest.open_plans_empty)}
        testId="digest-open-plans"
      >
        {digest.open_plans.map((plan) => <OpenPlan key={plan.id} plan={plan} />)}
      </DigestSection>
      <DigestSection
        title={tMoct(($) => $.inbox.digest.auto_defaulted)}
        empty={tMoct(($) => $.inbox.digest.auto_defaulted_empty)}
        testId="digest-auto-defaults"
      >
        {digest.auto_default_cards.map((card) => (
          <AutoDefaultCard key={card.id} card={card} workspaceId={workspaceId} />
        ))}
      </DigestSection>
    </div>
  );
}
