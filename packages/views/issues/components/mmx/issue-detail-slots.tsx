"use client";

import { useQuery } from "@tanstack/react-query";
import { useFeatureEnabled } from "@multica/core/config";
import { MMX_ASK_PLAN_FLAG, MMX_DECISIONS_FLAG } from "@multica/core/feature-flags";
import { useWorkspaceId } from "@multica/core/hooks";
import { issueDecisionRecordsOptions } from "@multica/core/issues/queries";
import { useThreadTimelineDisplayStore, useTimelineDisplayStore } from "@multica/core/issues/stores";
import type { Issue, IssueDecisionRecord } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { ArrowUpDown } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../../i18n";
import { AskPlanPanel } from "../ask-plan-panel";
import { epicStageSummary } from "../epic-stage";
import { OpenQuestionsSection } from "../open-questions-section";
import { ProgressRing } from "../progress-ring";

/**
 * Reading-order toggle for the Activity timeline: oldest-first (default) vs
 * newest-first for long-running issues and threads.
 */
export function IssueDetailMmxOrderToggle({ isThread = false }: { isThread?: boolean }) {
  const { t: tMoct } = useT("moct");
  const issueOrder = useTimelineDisplayStore((s) => s.order);
  const issueToggle = useTimelineDisplayStore((s) => s.toggleOrder);
  const threadOrder = useThreadTimelineDisplayStore((s) => s.order);
  const threadToggle = useThreadTimelineDisplayStore((s) => s.toggleOrder);
  const order = isThread ? threadOrder : issueOrder;
  const toggleOrder = isThread ? threadToggle : issueToggle;
  const newestFirst = order === "newest-first";

  return (
    <button
      type="button"
      onClick={toggleOrder}
      aria-pressed={newestFirst}
      title={tMoct(($) => $.issues.timeline.order_toggle_hint)}
      className="inline-flex h-7 w-7 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
    >
      <ArrowUpDown className="h-4 w-4" />
      <span className="sr-only">
        {tMoct(($) =>
          newestFirst
            ? $.issues.timeline.order_newest_first
            : $.issues.timeline.order_oldest_first,
        )}
      </span>
    </button>
  );
}

/**
 * Epic stage strip shown in the header whenever the issue has children.
 * Clicking jumps to the sub-issues section.
 */
export function IssueDetailMmxEpicStrip({
  childIssues,
  doneChildCount,
  onJumpToSubIssues,
}: {
  childIssues: Issue[];
  doneChildCount: number;
  onJumpToSubIssues: () => void;
}) {
  const { t } = useT("issues");
  if (childIssues.length === 0) return null;
  const stageSummary = epicStageSummary(childIssues);

  return (
    <button
      type="button"
      onClick={onJumpToSubIssues}
      title={stageSummary ?? t(($) => $.detail.sub_issues_label)}
      aria-label={t(($) => $.detail.sub_issues_label)}
      // eslint-disable-next-line no-restricted-syntax -- epic progress count pill button, mirrors the sub-issues section header count pill
      className="inline-flex items-center gap-1.5 rounded-full bg-muted/60 px-2 py-0.5 transition-colors hover:bg-muted"
    >
      <ProgressRing done={doneChildCount} total={childIssues.length} size={11} />
      <span className="text-micro text-muted-foreground tabular-nums font-medium">
        {doneChildCount}/{childIssues.length}
      </span>
      {stageSummary && (
        <span className="max-w-48 truncate text-micro text-muted-foreground tabular-nums">
          {stageSummary}
        </span>
      )}
    </button>
  );
}

function OwnerDecisionsContent({
  issueId,
  onJumpToComment,
}: {
  issueId: string;
  onJumpToComment: (commentId: string) => void;
}) {
  const wsId = useWorkspaceId();
  const { t: tMoct } = useT("moct");
  const decisionRecordsQuery = useQuery(issueDecisionRecordsOptions(wsId, issueId));
  const decisionRecords = decisionRecordsQuery.data ?? [];

  return (
    <section className="mt-6 max-md:mt-4" aria-labelledby="owner-decisions-heading">
      <h2 id="owner-decisions-heading" className="mb-2 text-label font-semibold text-foreground">
        {tMoct(($) => $.issues.detail.owner_decisions)}
      </h2>
      {decisionRecordsQuery.isLoading ? (
        <p className="text-label text-muted-foreground">
          {tMoct(($) => $.issues.detail.owner_decisions_loading)}
        </p>
      ) : decisionRecordsQuery.isError ? (
        <div className="flex items-center gap-2 text-label text-muted-foreground">
          <span>{tMoct(($) => $.issues.detail.owner_decisions_failed)}</span>
          <Button size="sm" variant="outline" onClick={() => void decisionRecordsQuery.refetch()}>
            {tMoct(($) => $.issues.detail.owner_decisions_retry)}
          </Button>
        </div>
      ) : decisionRecords.length === 0 ? (
        <p className="text-label text-muted-foreground">
          {tMoct(($) => $.issues.detail.owner_decisions_empty)}
        </p>
      ) : (
        <ul className="space-y-2">
          {decisionRecords.map((record: IssueDecisionRecord) => {
            const replacement = record.superseded_by_id
              ? decisionRecords.find((candidate) => candidate.id === record.superseded_by_id)
              : undefined;
            return (
              <li
                key={record.id}
                className={cn("rounded-md border border-border px-3 py-2", replacement && "opacity-50")}
              >
                {record.scope === "project" && (
                  <span className="text-micro text-muted-foreground">
                    {tMoct(($) => $.issues.detail.owner_decisions_project)}
                  </span>
                )}
                {record.problem && (
                  <p className="text-label text-muted-foreground">
                    <a
                      href={`#comment-${record.problem_comment_id ?? record.comment_id}`}
                      onClick={(event) => {
                        event.preventDefault();
                        onJumpToComment(record.problem_comment_id ?? record.comment_id);
                      }}
                      className="hover:underline"
                    >
                      {record.problem}
                    </a>
                  </p>
                )}
                <p className="text-body font-medium text-foreground">
                  <span aria-hidden="true">→ </span>
                  <a
                    href={`#comment-${record.comment_id}`}
                    onClick={(event) => {
                      event.preventDefault();
                      onJumpToComment(record.comment_id);
                    }}
                    className="hover:underline"
                  >
                    {record.decided}
                  </a>
                </p>
                {record.rationale && (
                  <p className="mt-1 whitespace-pre-wrap text-label text-muted-foreground">
                    {record.rationale}
                  </p>
                )}
                {replacement && (
                  <p className="mt-1 text-micro text-muted-foreground">
                    {tMoct(($) => $.issues.detail.owner_decisions_superseded, {
                      decision: replacement.decided,
                    })}
                  </p>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

/**
 * Owner decisions section for an issue. Hidden (and query skipped) when
 * `mmx_decisions` is disabled or on thread surfaces.
 */
export function IssueDetailMmxDecisionsSection({
  issueId,
  hidden = false,
  onJumpToComment,
}: {
  issueId: string;
  hidden?: boolean;
  onJumpToComment: (commentId: string) => void;
}) {
  const mmxDecisionsEnabled = useFeatureEnabled(MMX_DECISIONS_FLAG, true);
  if (hidden || !mmxDecisionsEnabled || !issueId) return null;
  return <OwnerDecisionsContent issueId={issueId} onJumpToComment={onJumpToComment} />;
}

/**
 * Open ask/plan panel above Activity (M-120). Hidden (and query skipped) when
 * `mmx_ask_plan` is disabled.
 */
export function IssueDetailMmxAskPlanSlot({ issueId }: { issueId: string }) {
  const mmxAskPlanEnabled = useFeatureEnabled(MMX_ASK_PLAN_FLAG, true);
  if (!mmxAskPlanEnabled) return null;
  return <AskPlanPanel issueId={issueId} />;
}

/**
 * Sidebar Open Questions section (M-81). Hidden (and query skipped) when
 * `mmx_ask_plan` is disabled.
 */
export function IssueDetailMmxOpenQuestionsSlot({ issueId }: { issueId: string }) {
  const mmxAskPlanEnabled = useFeatureEnabled(MMX_ASK_PLAN_FLAG, true);
  if (!mmxAskPlanEnabled) return null;
  return <OpenQuestionsSection issueId={issueId} />;
}
