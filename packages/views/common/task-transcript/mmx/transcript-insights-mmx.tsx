"use client";

import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Virtuoso } from "react-virtuoso";
import { LineChart, Line, XAxis, YAxis, Tooltip, ResponsiveContainer } from "recharts";
import { useInsightTabsStore } from "@multica/core/issues/stores";
import { taskContextReceiptOptions, taskInsightsOptions } from "@multica/core/agents/queries";
import { taskMemoryReportOptions } from "@multica/core/issues/queries";
import type { AgentTask, ContextReceipt, TaskMemoryReport } from "@multica/core/types/agent";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../../i18n";
import { isOutputTruncated } from "../build-timeline";
import type { TraceCallStep, TraceMessageStep, TraceRow, TraceStep } from "../build-steps";
import type { TranscriptDisplayRow } from "../transcript-steers";
import { topLevelSources, receiptWarnings } from "../context-receipt";
import { analyzePerf } from "../perf-analyzer";
import {
  buildContextBrowser,
  buildContextComposition,
  buildContextEvolution,
  buildDnaList,
  buildTelemetryEvolution,
  fidelityBadge,
  parseInitContext,
  type ContextCategoryKey,
} from "../context-insight";
import { StepTelemetryStrip } from "../step-telemetry-strip";
import { HiddenDetailsNotice } from "../tool-details-hidden";

export type TranscriptInsightTab = "transcript" | "trajectory" | "context";
export type TranscriptContextView = "browser" | "dna";
export type TranscriptChartMode = "total" | "delta";

/**
 * State, queries, and derived data for the Trajectory and Context insight tabs
 * in `AgentTranscriptDialog` (M-774). Held at the dialog root so switching tabs
 * preserves `contextView` and `chartMode` and query `enabled` gates stay exact.
 */
export function useTranscriptInsightsMmx({
  wsId,
  task,
  open,
}: {
  wsId: string;
  task: AgentTask;
  open: boolean;
}) {
  // The insight surfaces (Trajectory / Context tabs and their charts) are a
  // device preference, on by default; Settings → Preferences can turn them
  // off, which leaves this dialog on the plain Transcript tab (M-774).
  const insightEnabled = useInsightTabsStore((s) => s.enabled);
  const contextReceiptQuery = useQuery({
    ...taskContextReceiptOptions(wsId, task.id),
    enabled: insightEnabled && open && !!wsId && !!task.id,
  });
  const memoryReportQuery = useQuery({
    ...taskMemoryReportOptions(task.issue_id ?? "", task.id),
    enabled: insightEnabled && open && !!task.issue_id && !!task.id,
  });

  const [activeTab, setActiveTab] = useState<TranscriptInsightTab>("transcript");
  useEffect(() => {
    if (!insightEnabled) setActiveTab("transcript");
  }, [insightEnabled]);

  // Tier-2a step telemetry (M-774): fetched only while the dialog is open on
  // a tab that reads it. An empty telemetry list keeps every Tier-1 estimate.
  const insightsQuery = useQuery({
    ...taskInsightsOptions(wsId, task.id),
    enabled: open && !!wsId && !!task.id && (activeTab === "trajectory" || activeTab === "context"),
  });
  const tier2Telemetry = useMemo(
    () =>
      insightsQuery.data?.fidelity === "tier2_step_usage" ? (insightsQuery.data.telemetry ?? []) : [],
    [insightsQuery.data],
  );
  const hasStepTelemetry = tier2Telemetry.length > 0;
  const [contextView, setContextView] = useState<TranscriptContextView>("browser");
  const [chartMode, setChartMode] = useState<TranscriptChartMode>("total");

  const initContext = useMemo(() => {
    const raw = (task as { result?: unknown }).result && (task.result as { init_context?: unknown })?.init_context;
    return parseInitContext(raw);
  }, [task.result]);
  const lastContextTokens = (task as { result?: { last_context_tokens?: number } }).result?.last_context_tokens;

  const receipt = (contextReceiptQuery.data as { receipt?: unknown } | undefined)?.receipt as ContextReceipt | undefined;
  const receiptTokens = useMemo(() => {
    const out: Record<string, number> = {};
    if (receipt) {
      for (const s of topLevelSources(receipt)) {
        const key = s.kind ?? "system";
        out[key] = (out[key] ?? 0) + Math.ceil(s.bytes / 4);
      }
    }
    const mr = (memoryReportQuery.data as TaskMemoryReport | undefined)?.memory;
    if (mr && (mr.tokens ?? 0) > 0) {
      out.memory = (out.memory ?? 0) + Math.ceil(mr.tokens ?? 0);
    }
    return out;
  }, [receipt, memoryReportQuery.data]);
  const receiptWarns = useMemo(() => (receipt ? receiptWarnings(receipt) : []), [receipt]);

  return {
    insightEnabled,
    activeTab,
    setActiveTab,
    contextView,
    setContextView,
    chartMode,
    setChartMode,
    tier2Telemetry,
    hasStepTelemetry,
    initContext,
    lastContextTokens,
    receipt,
    receiptTokens,
    receiptWarns,
    memoryReportData: memoryReportQuery.data as TaskMemoryReport | undefined,
  };
}

export type TranscriptInsightsState = ReturnType<typeof useTranscriptInsightsMmx>;

/**
 * Derived Trajectory & Context memos computed once the dialog has assembled
 * `displayRows`, `lanes`, `steps`, and `usage`.
 */
export function useTranscriptInsightsData({
  insights,
  displayRows,
  lanes,
  steps,
  usage,
  toolDetailsHidden,
}: {
  insights: TranscriptInsightsState;
  displayRows: readonly TranscriptDisplayRow[];
  lanes: Parameters<typeof analyzePerf>[0]["lanes"];
  steps: readonly TraceStep[];
  usage: { input: number; output: number; cacheRead: number; cacheWrite: number } | null;
  toolDetailsHidden: boolean;
}) {
  const {
    hasStepTelemetry,
    tier2Telemetry,
    initContext,
    lastContextTokens,
    receiptTokens,
    receiptWarns,
    memoryReportData,
  } = insights;

  // The trajectory tab profiles tool activity; steered messages are not
  // tool steps and carry no seq for its selection model.
  const trajectoryRows = useMemo(
    () => displayRows.filter((row): row is TraceRow => row.kind !== "steer"),
    [displayRows],
  );

  const perfSummary = useMemo(
    () =>
      analyzePerf(
        {
          lanes,
          steps: steps as TraceStep[],
          usage: usage
            ? {
                input_tokens: usage.input,
                output_tokens: usage.output,
                cache_read_tokens: usage.cacheRead,
                cache_write_tokens: usage.cacheWrite,
              }
            : null,
        },
        hasStepTelemetry,
      ),
    [lanes, steps, usage, hasStepTelemetry],
  );

  const contextComposition = useMemo(
    () =>
      buildContextComposition({
        initContext,
        receiptTokens,
        steps: steps.map((s) => ({
          kind: s.kind,
          text: s.kind === "call" ? "" : (s as TraceMessageStep).item?.content ?? "",
          call: s.kind === "call" ? { input: (s as TraceCallStep).call?.input } : undefined,
          result: s.kind === "call" ? (s as TraceCallStep).result : undefined,
        })),
        lastContextTokens,
      }),
    [initContext, receiptTokens, steps, lastContextTokens],
  );

  const contextEvolution = useMemo(
    () =>
      // Measured per-step context sizes replace the stream estimate wholesale:
      // mixing measured totals with estimated deltas would double-count.
      hasStepTelemetry
        ? buildTelemetryEvolution(tier2Telemetry)
        : buildContextEvolution({
            steps: steps.map((s) => {
              if (s.kind === "call") {
                const c = s as TraceCallStep;
                const inputText = c.call?.input ? JSON.stringify(c.call.input) : "";
                const outputText = c.result?.output ?? "";
                return { seq: s.seq, text: inputText + outputText, kind: s.kind };
              }
              return { seq: s.seq, text: (s as TraceMessageStep).item?.content ?? "", kind: s.kind };
            }),
            initContext,
            lastContextTokens,
          }),
    [hasStepTelemetry, tier2Telemetry, steps, initContext, lastContextTokens],
  );

  const memoryWarnings = useMemo(() => {
    return receiptWarns.map((s) => s.name ?? s.kind);
  }, [receiptWarns]);

  const contextBrowserItems = useMemo(
    () =>
      buildContextBrowser({
        initContext,
        receiptWarnings: memoryWarnings,
        memoryEntries: memoryReportData?.memory?.entries,
        steps: steps.map((s) => ({
          seq: s.seq,
          tool: s.kind === "call" ? (s as TraceCallStep).tool : undefined,
          text: s.kind === "call" ? "" : (s as TraceMessageStep).item?.content ?? "",
          truncated:
            s.kind === "call" &&
            (s as TraceCallStep).result !== undefined &&
            isOutputTruncated((s as TraceCallStep).result!),
        })),
        toolDetailsHidden,
      }),
    [initContext, memoryWarnings, steps, toolDetailsHidden],
  );

  const dnaItems = useMemo(() => {
    const ordered: Array<{ seq: number; label: string; category: ContextCategoryKey; tokens: number }> = [];
    let seq = 0;
    const ic = initContext;
    if (ic && Array.isArray(ic.parts)) {
      for (const part of ic.parts) {
        const key = (part.part ?? part.kind ?? "system").toLowerCase();
        const cat: ContextCategoryKey = key.includes("skill")
          ? "skills"
          : key === "memory"
            ? "memory"
            : key === "tools"
              ? "tools"
              : key === "project"
                ? "rules"
                : key === "task"
                  ? "task"
                  : "system";
        ordered.push({ seq: seq++, label: part.part ?? part.kind ?? "part", category: cat, tokens: part.tokens ?? 0 });
        if (Array.isArray(part.entries)) {
          for (const e of part.entries) {
            ordered.push({
              seq: seq++,
              label: e.title ?? e.id ?? "entry",
              category: "memory",
              tokens: e.tokens ?? (e.bytes ? Math.ceil(e.bytes / 4) : Math.ceil((e.body ?? "").length / 4)),
            });
          }
        }
      }
    }
    for (const s of steps) {
      if (s.kind === "call") {
        ordered.push({ seq: seq++, label: (s as TraceCallStep).tool ?? "tool", category: "tools", tokens: 0 });
      } else {
        ordered.push({
          seq: seq++,
          label: (s as TraceMessageStep).item?.content?.slice(0, 40) ?? s.kind,
          category: s.kind === "thinking" ? "assistant" : "assistant",
          tokens: Math.ceil(((s as TraceMessageStep).item?.content ?? "").length / 4),
        });
      }
    }
    return buildDnaList(ordered);
  }, [initContext, steps]);

  return {
    trajectoryRows,
    perfSummary,
    contextComposition,
    contextEvolution,
    contextBrowserItems,
    dnaItems,
  };
}

export type TranscriptInsightsData = ReturnType<typeof useTranscriptInsightsData>;

/**
 * Tab switcher bar: Transcript | Trajectory | Context.
 * Hidden entirely when the insight surfaces are turned off in Settings.
 */
export function TranscriptInsightTabSwitcher({
  activeTab,
  onTabChange,
}: {
  activeTab: TranscriptInsightTab;
  onTabChange: (tab: TranscriptInsightTab) => void;
}) {
  const { t: tMoct } = useT("moct");
  return (
    <div className="flex items-center gap-2 border-b px-4 py-1.5 shrink-0">
      <div role="tablist" aria-label={tMoct(($) => $.agents.transcript.tab_transcript)} className="flex gap-1">
        {(["transcript", "trajectory", "context"] as const).map((tab) => (
          <button
            key={tab}
            role="tab"
            aria-selected={activeTab === tab}
            onClick={() => onTabChange(tab)}
            className={cn(
              "rounded-md px-2.5 py-1 text-caption",
              activeTab === tab ? "bg-muted font-medium" : "text-muted-foreground",
            )}
          >
            {tab === "transcript"
              ? tMoct(($) => $.agents.transcript.tab_transcript)
              : tab === "trajectory"
                ? tMoct(($) => $.agents.transcript.tab_trajectory)
                : tMoct(($) => $.agents.transcript.tab_context)}
          </button>
        ))}
      </div>
    </div>
  );
}

/** Trajectory insight tab panel (perf summary, slowest tools, telemetry, steps). */
export function TranscriptTrajectoryPanel({
  perfSummary,
  hasStepTelemetry,
  tier2Telemetry,
  trajectoryRows,
  onSelectSeq,
}: {
  perfSummary: TranscriptInsightsData["perfSummary"];
  hasStepTelemetry: boolean;
  tier2Telemetry: TranscriptInsightsState["tier2Telemetry"];
  trajectoryRows: TranscriptInsightsData["trajectoryRows"];
  onSelectSeq: (seq: number) => void;
}) {
  const { t: tMoct } = useT("moct");
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-3 p-4 overflow-auto">
      <div className="text-body font-medium">{tMoct(($) => $.agents.transcript.trajectory_perf_title)}</div>
      <div className="grid grid-cols-2 gap-2 text-caption sm:grid-cols-4">
        <div className="rounded-md border p-2">
          <div className="text-faint-foreground">{tMoct(($) => $.agents.transcript.trajectory_wall)}</div>
          <div className="tabular-nums">{perfSummary.wallMs} {tMoct(($) => $.agents.transcript.unit_ms)}</div>
        </div>
        <div className="rounded-md border p-2">
          <div className="text-faint-foreground">{tMoct(($) => $.agents.transcript.trajectory_model)}</div>
          <div className="tabular-nums">{perfSummary.modelMs} {tMoct(($) => $.agents.transcript.unit_ms)}</div>
        </div>
        <div className="rounded-md border p-2">
          <div className="text-faint-foreground">{tMoct(($) => $.agents.transcript.trajectory_tool)}</div>
          <div className="tabular-nums">{perfSummary.toolMs} {tMoct(($) => $.agents.transcript.unit_ms)}</div>
        </div>
        <div className="rounded-md border p-2">
          <div className="text-faint-foreground">{tMoct(($) => $.agents.transcript.trajectory_tools)}</div>
          <div className="tabular-nums">{perfSummary.toolCount}</div>
        </div>
        <div className="rounded-md border p-2">
          <div className="text-faint-foreground">{tMoct(($) => $.agents.transcript.trajectory_errors)}</div>
          <div className="tabular-nums">{perfSummary.errorCount}</div>
        </div>
        <div className="rounded-md border p-2">
          <div className="text-faint-foreground">{tMoct(($) => $.agents.transcript.trajectory_cache_hit)}</div>
          <div className="tabular-nums">{(perfSummary.cacheHitRatio * 100).toFixed(1)}%</div>
        </div>
        <div className="rounded-md border p-2">
          <div className="text-faint-foreground">{tMoct(($) => $.agents.transcript.trajectory_truncated)}</div>
          <div className="tabular-nums">{perfSummary.truncatedCount}</div>
        </div>
        <div className="rounded-md border p-2">
          <div className="text-faint-foreground">{tMoct(($) => $.agents.transcript.fidelity_label)}</div>
          <div className="tabular-nums text-micro">{perfSummary.fidelityBadge}</div>
        </div>
      </div>
      {perfSummary.slowestTools.length > 0 && (
        <div>
          <div className="mb-1 text-caption font-medium">{tMoct(($) => $.agents.transcript.trajectory_slowest_tools)}</div>
          <ul className="space-y-1 text-caption">
            {perfSummary.slowestTools.map((t2) => (
              <li key={t2.tool} className="flex justify-between">
                <span>{t2.tool}</span>
                <span className="tabular-nums">{t2.totalMs} {tMoct(($) => $.agents.transcript.unit_ms)} ({t2.count})</span>
              </li>
            ))}
          </ul>
        </div>
      )}
      {hasStepTelemetry && <StepTelemetryStrip telemetry={tier2Telemetry} />}
      <div className="min-h-0 flex-1">
        <Virtuoso
          style={{ height: "100%" }}
          data={trajectoryRows}
          computeItemKey={(_, row) => row.seq}
          itemContent={(_, row) => (
            <button type="button" className="block w-full text-left text-caption" onClick={() => onSelectSeq(row.seq)}>
              {row.kind === "group" ? row.tool : row.kind === "call" ? row.tool : row.kind}
            </button>
          )}
        />
      </div>
    </div>
  );
}

/** Context insight tab panel (composition, evolution chart, browser/DNA views). */
export function TranscriptContextPanel({
  insights,
  data,
  toolDetailsHidden,
}: {
  insights: TranscriptInsightsState;
  data: TranscriptInsightsData;
  toolDetailsHidden: boolean;
}) {
  const { t: tMoct } = useT("moct");
  const {
    initContext,
    lastContextTokens,
    receipt,
    hasStepTelemetry,
    chartMode,
    setChartMode,
    contextView,
    setContextView,
  } = insights;
  const { contextComposition, contextEvolution, contextBrowserItems, dnaItems } = data;
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-3 p-4 overflow-auto">
      {toolDetailsHidden && <HiddenDetailsNotice />}
      <div className="flex items-center gap-2">
        <div className="text-body font-medium">{tMoct(($) => $.agents.transcript.context_composition_title)}</div>
        <span className="rounded-full border px-2 py-0.5 text-micro">
          {(() => {
            const f = fidelityBadge({ initContext, lastContextTokens, hasReceipt: !!receipt, hasStepTelemetry });
            if (f === "Anchored (measured step telemetry)") return tMoct(($) => $.agents.transcript.fidelity_anchored_measured);
            if (f.startsWith("Anchored")) return tMoct(($) => $.agents.transcript.fidelity_anchored);
            if (f.startsWith("Estimated (receipt")) return tMoct(($) => $.agents.transcript.fidelity_estimated_receipt);
            return tMoct(($) => $.agents.transcript.fidelity_estimated_stream);
          })()}
        </span>
        {initContext?.band && (
          <span className="rounded-full border px-2 py-0.5 text-micro">
            {initContext.in_band ? tMoct(($) => $.agents.transcript.context_in_band) : tMoct(($) => $.agents.transcript.context_out_of_band)} · {tMoct(($) => $.agents.transcript.context_band_target)}
          </span>
        )}
      </div>
      <div className="space-y-1">
        {contextComposition.map((c) => (
          <div key={c.key} className="flex items-center gap-2 text-caption">
            <span className="w-32 shrink-0">
              {c.key === "system"
                ? tMoct(($) => $.agents.transcript.cat_system)
                : c.key === "rules"
                  ? tMoct(($) => $.agents.transcript.cat_rules)
                  : c.key === "skills"
                    ? tMoct(($) => $.agents.transcript.cat_skills)
                    : c.key === "memory"
                      ? tMoct(($) => $.agents.transcript.cat_memory)
                      : c.key === "task"
                        ? tMoct(($) => $.agents.transcript.cat_task)
                        : c.key === "assistant"
                          ? tMoct(($) => $.agents.transcript.cat_assistant)
                          : tMoct(($) => $.agents.transcript.cat_tools)}
            </span>
            <div className="h-2 flex-1 rounded-sm bg-muted">
              <div
                className="h-2 rounded-sm bg-brand"
                style={{ width: `${Math.min(100, (c.tokens / Math.max(1, contextComposition.reduce((s, x) => s + x.tokens, 0))) * 100)}%` }}
              />
            </div>
            <span className="w-16 text-right tabular-nums">{c.tokens}</span>
          </div>
        ))}
      </div>
      <div>
        <div className="mb-1 flex items-center gap-2 text-caption font-medium">
          {tMoct(($) => $.agents.transcript.context_evolution_title)}
          <button className="rounded-sm border px-2 py-0.5 text-micro" onClick={() => setChartMode(chartMode === "total" ? "delta" : "total")}>
            {chartMode === "total" ? tMoct(($) => $.agents.transcript.context_chart_total) : tMoct(($) => $.agents.transcript.context_chart_delta)}
          </button>
        </div>
        <div className="h-40">
          <ResponsiveContainer width="100%" height="100%">
            <LineChart data={contextEvolution}>
              <XAxis dataKey="seq" />
              <YAxis />
              <Tooltip />
              <Line type="monotone" dataKey={chartMode} stroke="var(--chart-1)" dot={false} />
            </LineChart>
          </ResponsiveContainer>
        </div>
      </div>
      <div className="flex gap-2">
        <button className="rounded-sm border px-2 py-0.5 text-micro" onClick={() => setContextView("browser")}>{tMoct(($) => $.agents.transcript.context_view_browser)}</button>
        <button className="rounded-sm border px-2 py-0.5 text-micro" onClick={() => setContextView("dna")}>{tMoct(($) => $.agents.transcript.context_view_dna)}</button>
      </div>
      {contextView === "browser" && (
        <div>
          <div className="mb-1 text-caption font-medium">{tMoct(($) => $.agents.transcript.context_browser_title)}</div>
          <ul className="space-y-1 text-caption">
            {contextBrowserItems.slice(0, 20).map((b) => (
              <li key={b.id} className="flex justify-between">
                <span>{toolDetailsHidden ? "•" : b.label}</span>
                <span className="tabular-nums">{b.tokens}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
      {contextView === "dna" && (
        <div>
          <div className="mb-1 text-caption font-medium">{tMoct(($) => $.agents.transcript.context_dna_title)}</div>
          <ul className="space-y-1 text-caption">
            {dnaItems.slice(0, 20).map((d) => (
              <li key={d.index} className="flex justify-between">
                <span>#{d.index} {toolDetailsHidden ? "•" : d.label}</span>
                <span className="tabular-nums">{d.tokens}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}
