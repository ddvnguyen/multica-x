"use client";

import { useCallback, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useFeatureEnabled } from "@multica/core/config";
import { MMX_ASK_PLAN_FLAG, MMX_TIERS_FLAG } from "@multica/core/feature-flags";
import { issueTasksOptions } from "@multica/core/issues/queries";
import type { AgentTask, TimelineEntry } from "@multica/core/types";
import { A2uiActionProvider } from "../../../rich-content/a2ui/action-context";
import { prefillCommentA2uiDraft } from "../a2ui-issue-actions";
import { ThreadAskCards } from "../ask-plan-panel";
import { TierBadge } from "../tier-badge";

/**
 * The run behind a comment, used to populate its tier badge (M-660). Reads the
 * same issue-tasks cache WakeupSourceChip and the execution log use, so a
 * comment header costs no extra request.
 */
function useSourceRunTask(
  issueId: string,
  taskId: string | null | undefined,
  enabled: boolean,
): AgentTask | undefined {
  const select = useCallback(
    (tasks: AgentTask[]) => (taskId ? tasks.find((task) => task.id === taskId) : undefined),
    [taskId],
  );
  const { data } = useQuery({
    ...issueTasksOptions(issueId),
    enabled: enabled && Boolean(taskId),
    select,
  });
  return data;
}

/**
 * Wraps a comment card with the MMX A2UI action handler so interactive A2UI
 * actions inside root or nested replies prefill the thread root's reply draft.
 */
export function CommentMmxCardProvider({
  issueId,
  rootCommentId,
  children,
}: {
  issueId: string;
  rootCommentId: string;
  children: ReactNode;
}) {
  return (
    <A2uiActionProvider
      onAction={(action) => prefillCommentA2uiDraft(issueId, rootCommentId, action)}
    >
      {children}
    </A2uiActionProvider>
  );
}

/**
 * The tier/model badge shown next to an agent comment header (M-660 / M-683 /
 * M-756). Prefers the read-time fields hydrated onto the entry (present even on
 * a cold client) and falls back to the cached run. Hidden when `mmx_tiers` is
 * disabled.
 */
export function CommentMmxTierBadge({
  issueId,
  entry,
}: {
  issueId: string;
  entry: TimelineEntry;
}) {
  const mmxTiersEnabled = useFeatureEnabled(MMX_TIERS_FLAG, true);
  const isAgent = entry.actor_type === "agent";
  const sourceTask = useSourceRunTask(issueId, entry.source_task_id, mmxTiersEnabled && isAgent);
  if (!mmxTiersEnabled || !isAgent) return null;

  const tierId = entry.source_tier_id ?? sourceTask?.tier_id ?? undefined;
  const tierName = entry.source_tier_name ?? sourceTask?.tier_name ?? undefined;
  const modelOverride = entry.source_model_override ?? sourceTask?.model_override ?? undefined;
  const runtimeId = entry.source_runtime_id ?? sourceTask?.runtime_id ?? undefined;
  if (!tierId && !modelOverride) return null;

  return (
    <TierBadge
      tierId={tierId}
      tierName={tierName}
      modelOverride={modelOverride}
      runtimeId={runtimeId}
    />
  );
}

/**
 * Renders open ask/plan question cards anchored to a thread comment (M-285).
 * Hidden (and query skipped) when `mmx_ask_plan` is disabled.
 */
export function CommentMmxAskSlot({
  issueId,
  commentId,
}: {
  issueId: string;
  commentId: string;
}) {
  const mmxAskPlanEnabled = useFeatureEnabled(MMX_ASK_PLAN_FLAG, true);
  if (!mmxAskPlanEnabled) return null;
  return <ThreadAskCards issueId={issueId} commentId={commentId} />;
}
