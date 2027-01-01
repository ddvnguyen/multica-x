"use client";

import { useCallback, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { clientErrorMessage } from "@multica/core/api";
import {
  mmxFeatureFlagsOptions,
  mmxFeaturesReleasesKeys,
  mmxReleaseQueueOptions,
  mmxReleaseStatusOptions,
  useUpdateMmxFeatureFlagMutation,
  type MmxFlagState,
} from "@multica/core/api/mmx/features-releases";
import { issueRouteRef, useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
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
import { useT } from "../../i18n";
import { AppLink } from "../../navigation";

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

export function FeaturesReleasesTab() {
  const { t } = useT("moct");
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const paths = useWorkspacePaths();
  const queryClient = useQueryClient();
  const [pendingKey, setPendingKey] = useState<string | null>(null);

  const flagsQuery = useQuery(mmxFeatureFlagsOptions(wsId));
  const statusQuery = useQuery(mmxReleaseStatusOptions(wsId));
  const queueQuery = useQuery(mmxReleaseQueueOptions(wsId));
  const updateFlag = useUpdateMmxFeatureFlagMutation(wsId);

  const flags = flagsQuery.data?.flags ?? [];
  const canEdit = Boolean(flagsQuery.data?.can_edit);
  const releaseStatus = statusQuery.data ?? null;
  const releaseQueue = queueQuery.data?.items ?? [];

  const loading = flagsQuery.isLoading || statusQuery.isLoading || queueQuery.isLoading;
  const refreshing = flagsQuery.isFetching || statusQuery.isFetching || queueQuery.isFetching;
  const firstError = flagsQuery.error ?? statusQuery.error ?? queueQuery.error;
  const errorMessage = firstError
    ? clientErrorMessage(firstError) ?? t(($) => $.settings.features_releases.load_error)
    : null;

  const handleRefresh = useCallback(() => {
    if (!wsId) return;
    void queryClient.invalidateQueries({ queryKey: mmxFeaturesReleasesKeys.all(wsId) });
  }, [queryClient, wsId]);

  const handleMutateFlag = useCallback(
    (key: string, enabled: boolean | null) => {
      if (!wsId || !canEdit) return;
      setPendingKey(key);
      updateFlag.mutate(
        { key, enabled },
        {
          onSuccess: (updated) => {
            if (enabled === null) {
              toast.success(
                t(($) => $.settings.features_releases.toast_reset, { key }),
              );
            } else if (updated.effective_enabled) {
              toast.success(
                t(($) => $.settings.features_releases.toast_toggled_on, {
                  name: updated.name,
                }),
              );
            } else {
              toast.success(
                t(($) => $.settings.features_releases.toast_toggled_off, {
                  name: updated.name,
                }),
              );
            }
          },
          onError: (err) => {
            toast.error(
              clientErrorMessage(err) ?? t(($) => $.settings.features_releases.update_error),
            );
          },
          onSettled: () => {
            setPendingKey(null);
          },
        },
      );
    },
    [wsId, canEdit, updateFlag, t],
  );

  const renderSourceBadge = (flag: MmxFlagState) => {
    if (flag.env_kill_switch) {
      return (
        <Badge variant="destructive" className="gap-1 text-micro font-medium">
          <AlertTriangle className="size-3" />
          {t(($) => $.settings.features_releases.flags.source_env_kill)}
        </Badge>
      );
    }
    if (flag.db_override !== null) {
      return (
        <Badge variant="secondary" className="text-micro font-medium">
          {t(($) => $.settings.features_releases.flags.source_db_override)}
        </Badge>
      );
    }
    return (
      <Badge variant="outline" className="text-micro font-normal text-muted-foreground">
        {flag.default_enabled
          ? t(($) => $.settings.features_releases.flags.source_default_on)
          : t(($) => $.settings.features_releases.flags.source_default_off)}
      </Badge>
    );
  };

  if (loading) {
    return (
      <div className="flex items-center justify-center py-16 text-muted-foreground">
        <Loader2 className="mr-2 size-4 animate-spin motion-reduce:animate-none" />
        {t(($) => $.settings.features_releases.loading)}
      </div>
    );
  }

  const currentEnvLabel =
    releaseStatus?.current_env ||
    t(($) => $.settings.features_releases.status.current_env_fallback);

  return (
    <div className="space-y-8 pb-8">
      <div className="flex items-start justify-between gap-4">
        <div className="space-y-1">
          <h2 className="text-title font-semibold tracking-tight">
            {t(($) => $.settings.features_releases.title)}
          </h2>
          <p className="text-body text-muted-foreground">
            {t(($) => $.settings.features_releases.subtitle, { code: "mmx_*" })}
          </p>
        </div>
        <Button
          variant="outline"
          size="sm"
          onClick={handleRefresh}
          disabled={refreshing}
          className="shrink-0 gap-2"
        >
          <RefreshCw
            className={`size-3.5 ${refreshing ? "animate-spin motion-reduce:animate-none" : ""}`}
          />
          {t(($) => $.settings.features_releases.refresh)}
        </Button>
      </div>

      {errorMessage && (
        <div className="rounded-md border border-destructive/40 bg-destructive/5 px-4 py-3 text-body text-destructive">
          {errorMessage}
        </div>
      )}

      {/* 1. Lane vs Production Release Status Banner */}
      <section className="space-y-3" aria-labelledby="release-status-heading">
        <div className="flex items-center gap-2">
          <Server className="size-4 text-muted-foreground" />
          <h3 id="release-status-heading" className="text-body font-medium">
            {t(($) => $.settings.features_releases.status.heading)}
          </h3>
        </div>
        <div className="grid gap-3 sm:grid-cols-3">
          <div className="rounded-lg border bg-card p-4">
            <div className="flex items-center justify-between gap-2">
              <span className="text-caption font-medium uppercase tracking-wide text-muted-foreground">
                {t(($) => $.settings.features_releases.status.this_server, {
                  env: currentEnvLabel,
                })}
              </span>
              <Badge
                variant="outline"
                className="gap-1 border-success/40 bg-success/10 text-micro text-success"
              >
                <CheckCircle2 className="size-3" />
                {t(($) => $.settings.features_releases.status.live)}
              </Badge>
            </div>
            <div className="mt-2 font-mono text-body font-medium">
              {releaseStatus?.version ||
                t(($) => $.settings.features_releases.status.unstamped)}
            </div>
            <div className="mt-1 flex items-center gap-2 text-caption text-muted-foreground">
              <span>
                {t(($) => $.settings.features_releases.status.sha, {
                  sha: shortCommit(releaseStatus?.commit),
                })}
              </span>
              {releaseStatus?.started_at && (
                <span>
                  {t(($) => $.settings.features_releases.status.up_since, {
                    when: formatTimestamp(releaseStatus.started_at),
                  })}
                </span>
              )}
            </div>
          </div>

          {(releaseStatus?.targets ?? []).map((target) => (
            <div key={target.label} className="rounded-lg border bg-card p-4">
              <div className="flex items-center justify-between gap-2">
                <span className="text-caption font-medium uppercase tracking-wide text-muted-foreground">
                  {target.label}
                </span>
                {!target.configured ? (
                  <Badge variant="outline" className="text-micro font-normal text-muted-foreground">
                    {t(($) => $.settings.features_releases.status.not_configured)}
                  </Badge>
                ) : target.reachable ? (
                  <Badge
                    variant="outline"
                    className="gap-1 border-success/40 bg-success/10 text-micro text-success"
                  >
                    <CheckCircle2 className="size-3" />
                    {t(($) => $.settings.features_releases.status.online)}
                  </Badge>
                ) : (
                  <Badge variant="destructive" className="gap-1 text-micro">
                    <XCircle className="size-3" />
                    {t(($) => $.settings.features_releases.status.unreachable)}
                  </Badge>
                )}
              </div>
              {target.configured ? (
                <>
                  <div className="mt-2 font-mono text-body font-medium">
                    {target.version ||
                      (target.reachable
                        ? t(($) => $.settings.features_releases.status.ok)
                        : "—")}
                  </div>
                  <div className="mt-1 truncate text-caption text-muted-foreground">
                    {target.reachable
                      ? t(($) => $.settings.features_releases.status.sha, {
                          sha: shortCommit(target.commit),
                        })
                      : target.error ||
                        t(($) => $.settings.features_releases.status.health_failed)}
                  </div>
                </>
              ) : (
                <div className="mt-2 text-caption text-muted-foreground">
                  {t(($) => $.settings.features_releases.status.configure_hint)}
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
            <h3 id="feature-flags-heading" className="text-body font-medium">
              {t(($) => $.settings.features_releases.flags.heading, { count: flags.length })}
            </h3>
          </div>
          {!canEdit && (
            <span className="text-caption text-muted-foreground">
              {t(($) => $.settings.features_releases.flags.read_only)}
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
                      <span className="text-body font-medium">{flag.name}</span>
                      <code className="rounded-sm bg-muted px-2 py-1 text-micro text-muted-foreground">
                        {flag.key}
                      </code>
                      {renderSourceBadge(flag)}
                      <Badge
                        variant={flag.effective_enabled ? "outline" : "secondary"}
                        className={
                          flag.effective_enabled
                            ? "border-success/40 text-micro text-success"
                            : "text-micro text-muted-foreground"
                        }
                      >
                        {flag.effective_enabled
                          ? t(($) => $.settings.features_releases.flags.effective_on)
                          : t(($) => $.settings.features_releases.flags.effective_off)}
                      </Badge>
                    </div>
                    <p className="text-caption text-muted-foreground">{flag.description}</p>
                    {flag.env_kill_switch && (
                      <p className="text-caption text-destructive">
                        {t(($) => $.settings.features_releases.flags.env_forced_off, {
                          envVar: `${flag.env_var}=false`,
                        })}
                      </p>
                    )}
                    {!flag.env_kill_switch && flag.updated_at && (
                      <p className="text-micro text-muted-foreground">
                        {t(($) => $.settings.features_releases.flags.override_updated, {
                          when: formatTimestamp(flag.updated_at),
                        })}
                      </p>
                    )}
                  </div>

                  <div className="flex shrink-0 items-center gap-3">
                    {canEdit && flag.db_override !== null && !flag.env_kill_switch && (
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={busy}
                        onClick={() => handleMutateFlag(flag.key, null)}
                        title={t(($) => $.settings.features_releases.flags.reset_title)}
                        className="h-7 gap-1 px-2 text-caption text-muted-foreground"
                      >
                        <RotateCcw className="size-3" />
                        {t(($) => $.settings.features_releases.flags.reset)}
                      </Button>
                    )}
                    {busy && (
                      <Loader2 className="size-3.5 animate-spin text-muted-foreground motion-reduce:animate-none" />
                    )}
                    <Switch
                      checked={flag.effective_enabled}
                      disabled={disabled}
                      onCheckedChange={(checked) => handleMutateFlag(flag.key, checked)}
                      aria-label={t(($) => $.settings.features_releases.flags.toggle_aria, {
                        name: flag.name,
                      })}
                    />
                  </div>
                </div>
              );
            })}
            {flags.length === 0 && (
              <div className="p-6 text-center text-body text-muted-foreground">
                {t(($) => $.settings.features_releases.flags.empty)}
              </div>
            )}
          </div>
        </div>
      </section>

      {/* 3. Owner Release Queue */}
      <section className="space-y-3" aria-labelledby="release-queue-heading">
        <div className="flex items-center justify-between gap-2">
          <h3 id="release-queue-heading" className="text-body font-medium">
            {t(($) => $.settings.features_releases.queue.heading, {
              count: releaseQueue.length,
            })}
          </h3>
          <span className="text-caption text-muted-foreground">
            {t(($) => $.settings.features_releases.queue.subtitle, {
              status: "in_review",
              marker: "Release:",
            })}
          </span>
        </div>

        <div className="overflow-hidden rounded-lg border bg-card">
          {releaseQueue.length > 0 ? (
            <div className="divide-y">
              {releaseQueue.map((item) => (
                <div
                  key={item.id}
                  className="flex flex-col gap-2 p-4 sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="min-w-0 space-y-1">
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-caption font-medium text-muted-foreground">
                        {item.identifier}
                      </span>
                      <span className="truncate text-body font-medium">{item.title}</span>
                    </div>
                    {item.release_note && (
                      <p className="truncate text-caption text-muted-foreground">
                        {item.release_note}
                      </p>
                    )}
                  </div>
                  <div className="flex shrink-0 items-center gap-3">
                    <span className="text-micro text-muted-foreground">
                      {formatTimestamp(item.updated_at)}
                    </span>
                    <AppLink
                      href={paths.issueDetail(issueRouteRef({ id: item.id, identifier: item.identifier }))}
                      className="inline-flex items-center gap-1 text-caption font-medium text-primary hover:underline"
                    >
                      {t(($) => $.settings.features_releases.queue.open)}
                      <ExternalLink className="size-3" />
                    </AppLink>
                  </div>
                </div>
              ))}
            </div>
          ) : (
            <div className="p-6 text-center text-body text-muted-foreground">
              {t(($) => $.settings.features_releases.queue.empty, {
                status: "in_review",
                marker: "Release:",
              })}
            </div>
          )}
        </div>
      </section>
    </div>
  );
}
