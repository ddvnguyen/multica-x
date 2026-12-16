"use client";

import { useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import { api } from "@multica/core/api";
import { useCurrentWorkspace, paths, issueRouteRef } from "@multica/core/paths";
import { workspaceWorkingAgentsOptions } from "@multica/core/agents";
import { resolvePublicFileUrl } from "@multica/core/workspace/avatar-url";
import type { Agent } from "@multica/core/types";
import type { FeedbackQueueItem } from "@multica/core/feedback";
import { useNavigation } from "../../navigation";
import { useLocale, useT } from "../../i18n";

/** Queue status pills, in the order the reports move through them. */
const STATUS_FILTERS = ["", "new", "triaged", "dismissed"] as const;
const TYPES = ["", "mmx", "workflow", "mcp", "other"] as const;
const SEVERITIES = ["", "low", "medium", "high", "critical"] as const;

type ClientLogError = { at: number; source: string; message: string };
type ClientLogCall = { method: string; path: string; status?: number; duration_ms?: number };

function logErrors(metadata: Record<string, unknown> | undefined): ClientLogError[] {
  const logs = metadata?.client_logs as { errors?: ClientLogError[] } | undefined;
  return Array.isArray(logs?.errors) ? logs.errors : [];
}

function logCalls(metadata: Record<string, unknown> | undefined): ClientLogCall[] {
  const logs = metadata?.client_logs as { api?: ClientLogCall[] } | undefined;
  return Array.isArray(logs?.api) ? logs.api : [];
}

/** "3h" style age, or an absolute date once it is older than a week. */
function age(iso: string, locale: string): string {
  const then = new Date(iso).getTime();
  if (!Number.isFinite(then)) return "";
  const seconds = Math.round((then - Date.now()) / 1000);
  const abs = Math.abs(seconds);
  const units: Array<[Intl.RelativeTimeFormatUnit, number]> = [
    ["second", 60],
    ["minute", 3600],
    ["hour", 86400],
    ["day", 604800],
  ];
  const formatter = new Intl.RelativeTimeFormat(locale, { numeric: "auto", style: "narrow" });
  if (abs >= 604800) return new Date(iso).toLocaleDateString(locale);
  for (const [unit, limit] of units) {
    if (abs < limit) {
      const divisor = unit === "second" ? 1 : unit === "minute" ? 60 : unit === "hour" ? 3600 : 86400;
      return formatter.format(Math.round(seconds / divisor), unit);
    }
  }
  return new Date(iso).toLocaleDateString(locale);
}

/** The host a report came from, e.g. "dsh · 0.4.2". */
function hostLabel(item: FeedbackQueueItem): string | null {
  const host = item.host?.host;
  if (!host) return null;
  const version = item.host?.version;
  return version ? `${host} · ${version}` : host;
}

/**
 * Reports (M-905): every feedback report filed against this workspace, with
 * its triage state and the card it turned into. Reporters can filter to their
 * own; triagers act on a report from the detail drawer without leaving.
 */
export function ReportsPage() {
  const { t } = useT("reports");
  const locale = useLocale();
  const workspace = useCurrentWorkspace();
  const navigation = useNavigation();
  const qc = useQueryClient();
  const [status, setStatus] = useState<string>("");
  const [type, setType] = useState<string>("");
  const [severity, setSeverity] = useState<string>("");
  const [mine, setMine] = useState<boolean>(false);
  const [selectedId, setSelectedId] = useState<string | null>(null);

  const wsId = workspace?.id ?? "";

  const { data, isLoading, refetch } = useQuery({
    queryKey: ["feedback", wsId, status, type, severity, mine],
    enabled: !!wsId,
    queryFn: () =>
      api.listFeedback({
        status: status || undefined,
        type: type || undefined,
        severity: severity || undefined,
        mine,
      }),
  });

  // Names for the assignee chips, and the live "an agent is on this card"
  // dot. Both are workspace reads the shell already caches.
  const { data: agents } = useQuery({
    queryKey: ["agents", wsId],
    queryFn: () => api.listAgents({ workspace_id: wsId, include_archived: true }),
    enabled: !!wsId,
  });
  const { data: workingAgents } = useQuery({
    ...workspaceWorkingAgentsOptions(wsId, "issue"),
    enabled: !!wsId,
  });

  const agentName = useMemo(() => {
    const byId = new Map<string, string>();
    for (const agent of (agents as Agent[] | undefined) ?? []) byId.set(agent.id, agent.name);
    return byId;
  }, [agents]);

  const { data: detail } = useQuery({
    queryKey: ["feedback-detail", selectedId],
    enabled: !!selectedId,
    queryFn: () => api.getFeedback(selectedId as string),
  });

  const items: FeedbackQueueItem[] = data?.items ?? [];

  const doPatch = async (id: string, body: { action: "dismiss" | "mark_triaged" | "file_card" }) => {
    await api.patchFeedback(id, body);
    await refetch();
    if (selectedId === id) {
      await qc.invalidateQueries({ queryKey: ["feedback-detail", id] });
    }
  };

  const isWorking = (item: FeedbackQueueItem) => {
    if (!item.issue_id || item.issue_assignee_type !== "agent") return false;
    return ((workingAgents ?? []) as Array<{ id: string; issue_ids: string[] }>).some(
      (agent) => agent.id === item.issue_assignee_id && agent.issue_ids.includes(item.issue_id as string),
    );
  };

  const assigneeLabel = (item: FeedbackQueueItem) => {
    if (!item.issue_assignee_id) return null;
    return agentName.get(item.issue_assignee_id) ?? item.issue_assignee_id.slice(0, 8);
  };

  const openIssue = (issueIdentifier: string | undefined, issueWorkspaceSlug: string | undefined) => {
    if (!issueIdentifier) return;
    const slug = issueWorkspaceSlug || workspace?.slug;
    if (!slug) return;
    // The card may live in the triage target workspace, not the reporter's.
    navigation.push(
      paths.workspace(slug).issueDetail(issueRouteRef({ id: "", identifier: issueIdentifier })),
    );
  };

  return (
    <div className="flex flex-1 min-h-0 flex-col">
      <div className="flex items-center gap-2 px-4 py-3 border-b shrink-0 flex-wrap">
        <h1 className="text-body font-medium mr-2">{t(($) => $.page.title)}</h1>
        <div role="group" aria-label={t(($) => $.page.filter_status)} className="flex items-center gap-1">
          {STATUS_FILTERS.map((value) => (
            <button
              key={value || "all"}
              type="button"
              aria-pressed={status === value}
              onClick={() => setStatus(value)}
              className={
                status === value
                  ? "rounded-md bg-muted px-2.5 py-0.5 text-caption font-medium"
                  : "rounded-md px-2.5 py-0.5 text-caption text-muted-foreground hover:bg-muted/60"
              }
            >
              {value === ""
                ? t(($) => $.page.filter_all)
                : value === "new"
                  ? t(($) => $.page.status_new)
                  : value === "triaged"
                    ? t(($) => $.page.status_triaged)
                    : t(($) => $.page.status_dismissed)}
            </button>
          ))}
        </div>
        <select value={type} onChange={(e) => setType(e.target.value)} className="rounded-md border px-2 py-1 text-body">
          {TYPES.map((v) => (
            <option key={v} value={v}>{v || t(($) => $.page.filter_type)}</option>
          ))}
        </select>
        <select value={severity} onChange={(e) => setSeverity(e.target.value)} className="rounded-md border px-2 py-1 text-body">
          {SEVERITIES.map((v) => (
            <option key={v} value={v}>{v || t(($) => $.page.filter_severity)}</option>
          ))}
        </select>
        <label className="flex items-center gap-1 text-caption">
          <Checkbox checked={mine} onCheckedChange={(v) => setMine(v === true)} />
          {t(($) => $.page.filter_mine)}
        </label>
      </div>

      <div className="flex flex-1 min-h-0">
        <div className="flex-1 overflow-auto">
          {isLoading && <div className="p-4 text-caption text-muted-foreground">{t(($) => $.page.loading)}</div>}
          {!isLoading && items.length === 0 && (
            <div className="p-4 text-caption text-muted-foreground">{t(($) => $.page.empty)}</div>
          )}
          <ul className="divide-y">
            {items.map((item) => (
              <li
                key={item.id}
                className={`px-4 py-3 cursor-pointer hover:bg-muted/40 ${selectedId === item.id ? "bg-muted/60" : ""}`}
                onClick={() => setSelectedId(item.id)}
              >
                <div className="flex items-center gap-2">
                  <span className="text-body font-medium truncate flex-1">
                    {String(item.message ?? "").slice(0, 120)}
                  </span>
                  {hostLabel(item) && (
                    <span
                      className="rounded-full border px-1.5 py-0.5 text-caption text-muted-foreground"
                      title={item.host?.route}
                    >
                      {hostLabel(item)}
                    </span>
                  )}
                  {item.type && <span className="text-caption text-muted-foreground">{item.type}</span>}
                  {item.severity && <span className="text-caption text-muted-foreground">{item.severity}</span>}
                  <span className="text-caption text-muted-foreground">{item.status}</span>
                </div>
                <div className="flex items-center gap-2 mt-1 text-caption text-muted-foreground">
                  {item.issue_identifier && (
                    <span className="truncate">
                      {item.issue_identifier}
                      {item.issue_status ? ` · ${item.issue_status}` : ""}
                    </span>
                  )}
                  {assigneeLabel(item) && (
                    <span className="truncate" title={t(($) => $.page.assignee)}>
                      {assigneeLabel(item)}
                    </span>
                  )}
                  {isWorking(item) && (
                    <span
                      className="size-1.5 shrink-0 rounded-full bg-success animate-pulse motion-reduce:animate-none"
                      role="img"
                      aria-label={t(($) => $.page.agent_running)}
                      title={t(($) => $.page.agent_running)}
                    />
                  )}
                  <span className="ml-auto shrink-0">{age(item.created_at, locale)}</span>
                </div>
              </li>
            ))}
          </ul>
        </div>

        {selectedId && (
          <div className="w-[420px] border-l overflow-auto p-4 shrink-0">
            <div className="flex items-center justify-between mb-3">
              <h2 className="text-body font-medium">{t(($) => $.detail.title)}</h2>
              <Button size="sm" variant="ghost" onClick={() => setSelectedId(null)}>
                {t(($) => $.detail.close)}
              </Button>
            </div>
            {!detail && <div className="text-caption text-muted-foreground">{t(($) => $.page.loading)}</div>}
            {detail && (
              <div className="space-y-3">
                <div className="text-caption text-muted-foreground">
                  {detail.status} · {detail.type} · {detail.severity}
                </div>
                <p className="text-body whitespace-pre-wrap">{detail.message}</p>
                {detail.has_screenshot && detail.screenshot_url && (
                  <img
                    src={resolvePublicFileUrl(detail.screenshot_url) ?? detail.screenshot_url}
                    alt={t(($) => $.detail.screenshot_alt)}
                    className="max-w-full rounded-md border"
                  />
                )}
                {detail.metadata?.host != null && (
                  <div className="text-caption">
                    <div className="font-medium">{t(($) => $.detail.host)}</div>
                    <pre className="text-caption bg-muted p-2 rounded-md overflow-auto">
                      {JSON.stringify(detail.metadata.host, null, 2)}
                    </pre>
                  </div>
                )}
                {logErrors(detail.metadata).length > 0 && (
                  <div className="text-caption">
                    <div className="font-medium">{t(($) => $.detail.client_logs)}</div>
                    <table className="mt-1 w-full text-caption">
                      <thead>
                        <tr className="text-left text-muted-foreground">
                          <th className="py-1 pr-2 font-normal">{t(($) => $.detail.log_source)}</th>
                          <th className="py-1 font-normal">{t(($) => $.detail.log_message)}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {logErrors(detail.metadata).map((entry, index) => (
                          <tr key={`${entry.at}-${index}`} className="border-t align-top">
                            <td className="py-1 pr-2 whitespace-nowrap">{entry.source}</td>
                            <td className="py-1 break-words">{entry.message}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
                {logCalls(detail.metadata).length > 0 && (
                  <div className="text-caption">
                    <div className="font-medium">{t(($) => $.detail.recent_calls)}</div>
                    <table className="mt-1 w-full text-caption">
                      <tbody>
                        {logCalls(detail.metadata).map((call, index) => (
                          <tr key={`${call.method}-${call.path}-${index}`} className="border-t">
                            <td className="py-1 pr-2 whitespace-nowrap">{call.method}</td>
                            <td className="py-1 pr-2 break-all">{call.path}</td>
                            <td className="py-1 whitespace-nowrap">{call.status ?? ""}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
                <div className="flex gap-2 pt-2 flex-wrap">
                  {detail.issue_identifier && (
                    <Button
                      size="sm"
                      onClick={() => openIssue(detail.issue_identifier, detail.issue_workspace_slug)}
                    >
                      {t(($) => $.actions.open_issue)}
                    </Button>
                  )}
                  {!detail.issue_id && (
                    <Button size="sm" onClick={() => doPatch(detail.id, { action: "file_card" })}>
                      {t(($) => $.actions.file_card)}
                    </Button>
                  )}
                  {detail.status !== "dismissed" && (
                    <Button size="sm" variant="ghost" onClick={() => doPatch(detail.id, { action: "dismiss" })}>
                      {t(($) => $.actions.dismiss)}
                    </Button>
                  )}
                  {detail.status !== "triaged" && detail.status !== "dismissed" && (
                    <Button size="sm" variant="ghost" onClick={() => doPatch(detail.id, { action: "mark_triaged" })}>
                      {t(($) => $.actions.mark_triaged)}
                    </Button>
                  )}
                </div>
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
