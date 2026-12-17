import type { AgentTask } from "@multica/core/types";

/** The run-record stamp as mobile surfaces render it. */
export interface RunTierLabel {
  /** Tier name at read time, else the tier id prefix, else "". */
  name: string;
  /** Concrete model stamped on the run, else "". */
  model: string;
  /** Minimal chip label: the tier name (or the model alone), or null when the run carries neither. */
  text: string | null;
  /** Queued row waiting on this tier's capacity. */
  parked: boolean;
}

type TierFields = Pick<
  AgentTask,
  "tier_id" | "tier_name" | "model_override" | "tier_parked"
>;

/**
 * Mobile counterpart of the web `TierBadge` text: the same read-time fields
 * (`tier_name`, `model_override`) rendered as one minimal label (M-999), with no
 * tooltip and no tier-catalog lookup — mobile has no hover surface, and the
 * payload stamp already survives a renamed or deleted tier (M-660).
 *
 * A plain-agent run carries neither field and yields `text: null`, so callers
 * render nothing extra.
 */
export function runTierLabel(task: TierFields): RunTierLabel {
  const name = task.tier_name?.trim() || (task.tier_id ? task.tier_id.slice(0, 8) : "");
  const model = task.model_override?.trim() || "";
  // M-999: the stamp is the compact tier label only; model/parked detail stays
  // out of the row chip (the model remains available on `model`).
  const text = name || model;
  return { name, model, text: text || null, parked: task.tier_parked === true };
}
