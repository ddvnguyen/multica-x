import type { ModelTier } from "../../types/workspace";

/** M-1330: fork-owned extension of the tiers API contract. */
export type MmxModelTier = ModelTier & {
  /** Recommended min_difficulty for Auto (cost-band-clamped quality floor). */
  suggested_min_difficulty?: number;
  /** Empirical quality blended from recent run scores (n>=5). */
  empirical_quality?: number | null;
  /** Run-score sample count behind empirical_quality. */
  empirical_runs?: number;
};
