"use client";

import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button } from "@multica/ui/components/ui/button";
import { api } from "@multica/core/api";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useNavigation } from "../../navigation";
import { useT } from "../../i18n";

const STATUSES = ["", "new", "triaged", "dismissed"] as const;
const TYPES = ["", "mmx", "workflow", "mcp", "other"] as const;
const SEVERITIES = ["", "low", "medium", "high", "critical"] as const;

export function ReportsPage() {
  const { t } = useT("reports");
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

  const { data: detail } = useQuery({
    queryKey: ["feedback-detail", selectedId],
    enabled: !!selectedId,
    queryFn: () => api.getFeedback(selectedId as string),
  });

  const items: any[] = (data as any)?.items ?? [];

  const doPatch = async (id: string, body: { action: string; issue_id?: string }) => {
    await api.patchFeedback(id, body);
    await refetch();
    if (selectedId === id) {
      qc.invalidateQueries({ queryKey: ["feedback-detail", id] });
    }
  };

  return (
    <div className="flex flex-1 min-h-0 flex-col">
      <div className="flex items-center gap-2 px-4 py-3 border-b shrink-0 flex-wrap">
        <h1 className="text-body font-medium mr-2">{t(($) => $.page.title)}</h1>
        <select value={status} onChange={(e) => setStatus(e.target.value)} className="rounded-md border px-2 py-1 text-body">
          {STATUSES.map((s) => (
            <option key={s} value={s}>{s || t(($) => $.page.filter_all)}</option>
          ))}
        </select>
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
          <input type="checkbox" checked={mine} onChange={(e) => setMine(e.target.checked)} />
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
            {items.map((item: any) => (
              <li
                key={item.id}
                className={`px-4 py-3 cursor-pointer hover:bg-muted/40 ${selectedId === item.id ? "bg-muted/60" : ""}`}
                onClick={() => setSelectedId(item.id)}
              >
                <div className="flex items-center gap-2">
                  <span className="text-body font-medium truncate flex-1">{String(item.message ?? "").slice(0, 120)}</span>
                  {item.type && <span className="text-caption text-muted-foreground">{item.type}</span>}
                  {item.severity && <span className="text-caption text-muted-foreground">{item.severity}</span>}
                  <span className="text-caption text-muted-foreground">{item.status}</span>
                </div>
                <div className="flex items-center gap-2 mt-1 text-caption text-muted-foreground">
                  {item.issue_identifier && <span>{item.issue_identifier} · {item.issue_status}</span>}
                  <span>{new Date(item.created_at).toLocaleString()}</span>
                </div>
              </li>
            ))}
          </ul>
        </div>

        {selectedId && (
          <div className="w-[420px] border-l overflow-auto p-4 shrink-0">
            <div className="flex items-center justify-between mb-3">
              <h2 className="text-body font-medium">{t(($) => $.detail.title)}</h2>
              <Button size="sm" variant="ghost" onClick={() => setSelectedId(null)}>{t(($) => $.detail.close)}</Button>
            </div>
            {!detail && <div className="text-caption text-muted-foreground">{t(($) => $.page.loading)}</div>}
            {detail && (
              <div className="space-y-3">
                <div className="text-caption text-muted-foreground">{detail.status} · {detail.type} · {detail.severity}</div>
                <p className="text-body whitespace-pre-wrap">{detail.message}</p>
                {detail.has_screenshot && detail.screenshot_url && (
                  <img src={detail.screenshot_url} alt={t(($) => $.detail.screenshot_alt)} className="max-w-full rounded-md border" />
                )}
                {detail.metadata?.host && (
                  <div className="text-caption">
                    <div className="font-medium">{t(($) => $.detail.host)}</div>
                    <pre className="text-xs bg-muted p-2 rounded-md overflow-auto">{JSON.stringify(detail.metadata.host, null, 2)}</pre>
                  </div>
                )}
                {detail.metadata?.client_logs && (
                  <div className="text-caption">
                    <div className="font-medium">{t(($) => $.detail.client_logs)}</div>
                    <pre className="text-xs bg-muted p-2 rounded-md overflow-auto max-h-60">{JSON.stringify(detail.metadata.client_logs, null, 2)}</pre>
                  </div>
                )}
                <div className="flex gap-2 pt-2">
                  {detail.issue_identifier && (
                    <Button size="sm" onClick={() => navigation.push(`/issues/${detail.issue_identifier}`)}>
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
