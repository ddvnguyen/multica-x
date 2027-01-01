"use client";

import { useCallback, useEffect, useState } from "react";
import { toast } from "sonner";
import { api, clientErrorMessage } from "@multica/core/api";
import { useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { Switch } from "@multica/ui/components/ui/switch";
import {
  AlertTriangle,
  CheckCircle2,
  ExternalLink,
  Flag,
  Loader2,
  RefreshCw,
  RotateCcw,
  Server,
  XCircle,
} from "@multica/ui/icons";
import { AppLink } from "../../navigation";

export interface MmxFlagState {
  key: string;
  name: string;
  description: string;
  env_var: string;
  default_enabled: boolean;
  frontend_public: boolean;
  env_kill_switch: boolean;
  db_override: boolean | null;
  effective_enabled: boolean;
  source: string;
  updated_by?: string;
  updated_at?: string;
}

export interface MmxFeatureFlagsResponse {
  flags: MmxFlagState[];
  can_edit: boolean;
}

export interface MmxEnvHealth {
  label: string;
  configured: boolean;
  reachable: boolean;
  url?: string;
  version?: string;
  commit?: string;
  error?: string;
}

export interface MmxReleaseStatusResponse {
  current_env: string;
  version: string;
  commit: string;
  started_at: string;
  targets: MmxEnvHealth[];
}

export interface MmxReleaseQueueItem {
  id: string;
  identifier: string;
  title: string;
  priority: string;
  updated_at: string;
  release_note: string;
}

export interface MmxReleaseQueueResponse {
  items: MmxReleaseQueueItem[];
}

function shortCommit(sha?: string): string {
  if (!sha) return "unknown";
  return sha.length > 9 ? sha.slice(0, 9) : sha;
}

function formatTimestamp(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

function sourceBadge(flag: MmxFlagState) {
  if (flag.env_kill_switch) {
    return (
      <Badge variant="destructive" className="gap-1 text-[11px] font-medium">
        <AlertTriangle className="size-3" />
        Env Kill-Switch
      </Badge>
    );
  }
  if (flag.db_override !== null) {
    return (
      <Badge variant="secondary" className="text-[11px] font-medium">
        DB Override
      </Badge>
    );
  }
  return (
    <Badge variant="outline" className="text-[11px] font-normal text-muted-foreground">
      Default ({flag.default_enabled ? "ON" : "OFF"})
    </Badge>
  );
}

export function FeaturesReleasesTab() {
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const paths = useWorkspacePaths();

  const [flags, setFlags] = useState<MmxFlagState[]>([]);
  const [canEdit, setCanEdit] = useState(false);
  const [releaseStatus, setReleaseStatus] = useState<MmxReleaseStatusResponse | null>(null);
  const [releaseQueue, setReleaseQueue] = useState<MmxReleaseQueueItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [pendingKey, setPendingKey] = useState<string | null>(null);

  const loadAll = useCallback(
    async (isRefresh = false) => {
      if (!wsId) return;
      if (isRefresh) setRefreshing(true);
      else setLoading(true);
      setError(null);
      const base = `/api/workspaces/${encodeURIComponent(wsId)}/mmx`;
      try {
        const [flagsResp, statusResp, queueResp] = await Promise.all([
          api.request<MmxFeatureFlagsResponse>(`${base}/feature-flags`),
          api.request<MmxReleaseStatusResponse>(`${base}/releases/status`),
          api.request<MmxReleaseQueueResponse>(`${base}/releases/queue`),
        ]);
        setFlags(flagsResp?.flags ?? []);
        setCanEdit(Boolean(flagsResp?.can_edit));
        setReleaseStatus(statusResp ?? null);
        setReleaseQueue(queueResp?.items ?? []);
      } catch (err) {
        setError(clientErrorMessage(err) ?? "Failed to load features and releases.");
      } finally {
        setLoading(false);
        setRefreshing(false);
      }
    },
    [wsId],
  );

  useEffect(() => {
    void loadAll(false);
  }, [loadAll]);

  const mutateFlag = useCallback(
    async (key: string, enabled: boolean | null) => {
      if (!wsId || !canEdit) return;
      setPendingKey(key);
      try {
        const updated = await api.request<MmxFlagState>(
          `/api/workspaces/${encodeURIComponent(wsId)}/mmx/feature-flags/${encodeURIComponent(key)}`,
          {
            method: "PUT",
            body: JSON.stringify({ enabled }),
          },
        );
        setFlags((prev) => prev.map((f) => (f.key === key ? updated : f)));
        toast.success(
          enabled === null
            ? `Reset ${key} to default`
            : `${updated.name} turned ${updated.effective_enabled ? "ON" : "OFF"}`,
        );
      } catch (err) {
        toast.error(clientErrorMessage(err) ?? "Failed to update feature flag.");
      } finally {
        setPendingKey(null);
      }
    },
    [wsId, canEdit],
  );

  if (loading) {
    return (
      <div className="flex items-center justify-center py-16 text-muted-foreground">
        <Loader2 className="mr-2 size-4 animate-spin" />
        Loading features and releases…
      </div>
    );
  }

  return (
    <div className="space-y-8 pb-8">
      <div className="flex items-start justify-between gap-4">
        <div className="space-y-1">
          <h2 className="text-lg font-semibold tracking-tight">Features &amp; Releases</h2>
          <p className="text-sm text-muted-foreground">
            Instant kill-switches for <code className="rounded bg-muted px-1 py-0.5 text-xs">mmx_*</code>{" "}
            feature flags and live lane vs. production release visibility.
          </p>
        </div>
        <Button
          variant="outline"
          size="sm"
          onClick={() => void loadAll(true)}
          disabled={refreshing}
          className="shrink-0 gap-1.5"
        >
          <RefreshCw className={`size-3.5 ${refreshing ? "animate-spin" : ""}`} />
          Refresh
        </Button>
      </div>

      {error && (
        <div className="rounded-md border border-destructive/40 bg-destructive/5 px-4 py-3 text-sm text-destructive">
          {error}
        </div>
      )}

      {/* 1. Lane vs Production Release Status Banner */}
      <section className="space-y-3" aria-labelledby="release-status-heading">
        <div className="flex items-center gap-2">
          <Server className="size-4 text-muted-foreground" />
          <h3 id="release-status-heading" className="text-sm font-medium">
            Release Status
          </h3>
        </div>
        <div className="grid gap-3 sm:grid-cols-3">
          <div className="rounded-lg border bg-card p-4">
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
                This Server ({releaseStatus?.current_env || "current"})
              </span>
              <Badge variant="default" className="gap-1 bg-emerald-600 text-[11px] hover:bg-emerald-600 dark:bg-emerald-500">
                <CheckCircle2 className="size-3" />
                Live
              </Badge>
            </div>
            <div className="mt-2 font-mono text-sm font-medium">
              {releaseStatus?.version || "unstamped"}
            </div>
            <div className="mt-1 flex items-center gap-2 text-xs text-muted-foreground">
              <span>sha {shortCommit(releaseStatus?.commit)}</span>
              {releaseStatus?.started_at && (
                <span>• up {formatTimestamp(releaseStatus.started_at)}</span>
              )}
            </div>
          </div>

          {(releaseStatus?.targets ?? []).map((target) => (
            <div key={target.label} className="rounded-lg border bg-card p-4">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
                  {target.label}
                </span>
                {!target.configured ? (
                  <Badge variant="outline" className="text-[11px] font-normal text-muted-foreground">
                    Not configured
                  </Badge>
                ) : target.reachable ? (
                  <Badge variant="default" className="gap-1 bg-emerald-600 text-[11px] hover:bg-emerald-600 dark:bg-emerald-500">
                    <CheckCircle2 className="size-3" />
                    Online
                  </Badge>
                ) : (
                  <Badge variant="destructive" className="gap-1 text-[11px]">
                    <XCircle className="size-3" />
                    Unreachable
                  </Badge>
                )}
              </div>
              {target.configured ? (
                <>
                  <div className="mt-2 font-mono text-sm font-medium">
                    {target.version || (target.reachable ? "ok" : "—")}
                  </div>
                  <div className="mt-1 truncate text-xs text-muted-foreground">
                    {target.reachable
                      ? `sha ${shortCommit(target.commit)}`
                      : target.error || "Health check failed"}
                  </div>
                </>
              ) : (
                <div className="mt-2 text-xs text-muted-foreground">
                  Set lane/prod health URL in server env to monitor live builds.
                </div>
              )}
            </div>
          ))}
        </div>
      </section>

      {/* 2. Feature Flags Panel */}
      <section className="space-y-3" aria-labelledby="feature-flags-heading">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Flag className="size-4 text-muted-foreground" />
            <h3 id="feature-flags-heading" className="text-sm font-medium">
              MMX Feature Flags ({flags.length})
            </h3>
          </div>
          {!canEdit && (
            <span className="text-xs text-muted-foreground">
              Read-only — only a workspace owner can toggle flags.
            </span>
          )}
        </div>

        <div className="overflow-hidden rounded-lg border bg-card">
          <div className="divide-y">
            {flags.map((flag) => {
              const busy = pendingKey === flag.key;
              const disabled = !canEdit || flag.env_kill_switch || busy;
              return (
                <div
                  key={flag.key}
                  className="flex flex-col gap-3 p-4 sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-sm font-medium">{flag.name}</span>
                      <code className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">
                        {flag.key}
                      </code>
                      {sourceBadge(flag)}
                      <Badge
                        variant={flag.effective_enabled ? "outline" : "secondary"}
                        className={
                          flag.effective_enabled
                            ? "border-emerald-500/40 text-[11px] text-emerald-700 dark:text-emerald-400"
                            : "text-[11px] text-muted-foreground"
                        }
                      >
                        Effective: {flag.effective_enabled ? "ON" : "OFF"}
                      </Badge>
                    </div>
                    <p className="text-xs text-muted-foreground">{flag.description}</p>
                    {flag.env_kill_switch && (
                      <p className="text-xs text-destructive">
                        Forced OFF by server env <code className="font-mono">{flag.env_var}=false</code>.
                      </p>
                    )}
                    {!flag.env_kill_switch && flag.updated_at && (
                      <p className="text-[11px] text-muted-foreground">
                        Override updated {formatTimestamp(flag.updated_at)}
                      </p>
                    )}
                  </div>

                  <div className="flex shrink-0 items-center gap-2.5">
                    {canEdit && flag.db_override !== null && !flag.env_kill_switch && (
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={busy}
                        onClick={() => void mutateFlag(flag.key, null)}
                        title="Reset to code default"
                        className="h-7 gap-1 px-2 text-xs text-muted-foreground"
                      >
                        <RotateCcw className="size-3" />
                        Reset
                      </Button>
                    )}
                    {busy && <Loader2 className="size-3.5 animate-spin text-muted-foreground" />}
                    <Switch
                      checked={flag.effective_enabled}
                      disabled={disabled}
                      onCheckedChange={(checked) => void mutateFlag(flag.key, checked)}
                      aria-label={`Toggle ${flag.name}`}
                    />
                  </div>
                </div>
              );
            })}
            {flags.length === 0 && (
              <div className="p-6 text-center text-sm text-muted-foreground">
                No feature flags returned by server.
              </div>
            )}
          </div>
        </div>
      </section>

      {/* 3. Owner Release Queue */}
      <section className="space-y-3" aria-labelledby="release-queue-heading">
        <div className="flex items-center justify-between gap-2">
          <h3 id="release-queue-heading" className="text-sm font-medium">
            Owner Release Queue ({releaseQueue.length})
          </h3>
          <span className="text-xs text-muted-foreground">
            Recent <code className="rounded bg-muted px-1 py-0.5 text-[11px]">in_review</code> issues
            carrying a <code className="rounded bg-muted px-1 py-0.5 text-[11px]">Release:</code> action
          </span>
        </div>

        <div className="overflow-hidden rounded-lg border bg-card">
          {releaseQueue.length > 0 ? (
            <div className="divide-y">
              {releaseQueue.map((item) => (
                <div
                  key={item.id}
                  className="flex flex-col gap-2 p-3.5 sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="min-w-0 space-y-1">
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-xs font-medium text-muted-foreground">
                        {item.identifier}
                      </span>
                      <span className="truncate text-sm font-medium">{item.title}</span>
                    </div>
                    {item.release_note && (
                      <p className="truncate text-xs text-muted-foreground">
                        {item.release_note}
                      </p>
                    )}
                  </div>
                  <div className="flex shrink-0 items-center gap-3">
                    <span className="text-[11px] text-muted-foreground">
                      {formatTimestamp(item.updated_at)}
                    </span>
                    <AppLink
                      href={paths.issueDetail(item.id)}
                      className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline"
                    >
                      Open
                      <ExternalLink className="size-3" />
                    </AppLink>
                  </div>
                </div>
              ))}
            </div>
          ) : (
            <div className="p-6 text-center text-sm text-muted-foreground">
              No <code className="rounded bg-muted px-1 py-0.5 text-xs">in_review</code> issues
              currently carry a <code className="rounded bg-muted px-1 py-0.5 text-xs">Release:</code>{" "}
              action.
            </div>
          )}
        </div>
      </section>
    </div>
  );
}
