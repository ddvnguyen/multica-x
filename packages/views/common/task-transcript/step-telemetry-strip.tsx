"use client";

import { cn } from "@multica/ui/lib/utils";
import type { TelemetryEntry } from "@multica/core/types/agent";
import { useT } from "../../i18n";

/**
 * Measured per-step token rows (Tier-2a) for the Trajectory tab. Rendered
 * only when the insights endpoint reports `tier2_step_usage`; each row is
 * one telemetry event straight from the daemon, so compaction rows are
 * visible as their own kind rather than inferred from the transcript.
 */
export function StepTelemetryStrip({ telemetry }: { telemetry: TelemetryEntry[] }) {
  const { t } = useT("moct");
  if (telemetry.length === 0) return null;
  const unit = t(($) => $.agents.transcript.unit_ms);
  return (
    <div>
      <div className="mb-1 text-caption font-medium">
        {t(($) => $.agents.transcript.trajectory_step_telemetry_title)}
      </div>
      <ul className="space-y-1 text-caption">
        {telemetry.map((e) => (
          <li
            key={e.seq}
            data-testid={e.event_kind === "compaction" ? "telemetry-compaction-row" : undefined}
            className={cn(
              "flex justify-between gap-2 rounded-sm border px-2 py-0.5 tabular-nums",
              e.event_kind === "compaction" && "border-brand",
            )}
          >
            <span className="min-w-0 truncate">
              {t(($) => $.agents.transcript.trajectory_step_telemetry_row, {
                seq: e.seq,
                kind: e.event_kind,
                model: e.model || "—",
                tokens: e.input_tokens + e.output_tokens + e.cache_read_tokens + e.cache_write_tokens,
                ctx: e.context_tokens,
                duration: e.duration_ms,
                unit,
              })}
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}
