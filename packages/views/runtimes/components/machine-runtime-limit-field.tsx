"use client";

import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import type { AgentRuntime } from "@multica/core/types";
import { useFeatureEnabled } from "@multica/core/config";
import {
  AGENT_MAX_CONCURRENT_TASKS_MAX,
  AGENT_MAX_CONCURRENT_TASKS_MIN,
} from "@multica/core/agents";
import { api } from "@multica/core/api";
import type { MachineRuntimeLimit } from "@multica/core/api/machine-limit";
import {
  machineRuntimeLimitKey,
  machineRuntimeLimitOptions,
} from "@multica/core/runtimes/machine-limit";
import { isImeComposing } from "@multica/core/utils";
import { Input } from "@multica/ui/components/ui/input";
import { ObjectPanelSection } from "../../layout/object-page";
import { useT } from "../../i18n";
import { parseRuntimeConcurrencyDraft } from "./runtime-concurrency-field";

/**
 * Machine-wide concurrency cap (M-1135 S2): one limit shared by the same
 * owner's runtime instances across workspaces on one machine. Hidden unless the
 * mmx_shared_config flag is on and the runtime has a local machine identity.
 */
export function MachineRuntimeLimitField({
  runtime,
  canEdit,
}: {
  runtime: AgentRuntime;
  canEdit: boolean;
}) {
  const enabled = useFeatureEnabled("mmx_shared_config", false);
  if (
    !enabled ||
    runtime.runtime_mode !== "local" ||
    !runtime.daemon_id ||
    !runtime.owner_id
  ) {
    return null;
  }
  return <MachineRuntimeLimitQuery runtime={runtime} canEdit={canEdit} />;
}

function MachineRuntimeLimitQuery({
  runtime,
  canEdit,
}: {
  runtime: AgentRuntime;
  canEdit: boolean;
}) {
  const query = useQuery(machineRuntimeLimitOptions(runtime.id));
  if (query.isLoading || query.isError || !query.data?.supported) {
    return null;
  }
  return (
    <MachineRuntimeLimitEditor
      runtimeId={runtime.id}
      data={query.data}
      canEdit={canEdit}
    />
  );
}

function MachineRuntimeLimitEditor({
  runtimeId,
  data,
  canEdit,
}: {
  runtimeId: string;
  data: MachineRuntimeLimit;
  canEdit: boolean;
}) {
  const { t } = useT("runtimes");
  const queryClient = useQueryClient();
  const value = data.max_concurrent ?? null;
  const toDraft = (v: number | null) => (v === null ? "" : String(v));
  const [draft, setDraft] = useState(toDraft(value));

  useEffect(() => setDraft(toDraft(value)), [value]);

  const mutation = useMutation({
    mutationFn: (next: number | null) =>
      api.updateMachineRuntimeLimit(runtimeId, next),
    onSuccess: (updated) => {
      queryClient.setQueryData(machineRuntimeLimitKey(runtimeId), updated);
      toast.success(t(($) => $.detail.machine_limit_saved));
    },
    onError: (err: unknown) => {
      setDraft(toDraft(value));
      toast.error(
        err instanceof Error && err.message
          ? err.message
          : t(($) => $.detail.machine_limit_failed),
      );
    },
  });

  const commit = () => {
    const next = parseRuntimeConcurrencyDraft(draft);
    if (next === undefined) {
      setDraft(toDraft(value));
      return;
    }
    if (next === value) return;
    mutation.mutate(next);
  };

  return (
    <ObjectPanelSection title={t(($) => $.detail.machine_limit_title)}>
      <div className="pr-0.5 pt-1">
        {!canEdit ? (
          <span className="font-mono text-caption tabular-nums text-muted-foreground">
            {value ?? t(($) => $.detail.concurrency_none)}
          </span>
        ) : (
          <Input
            id="runtime-machine-limit"
            type="number"
            name="runtime-machine-limit"
            autoComplete="off"
            inputMode="numeric"
            min={AGENT_MAX_CONCURRENT_TASKS_MIN}
            max={AGENT_MAX_CONCURRENT_TASKS_MAX}
            placeholder={t(($) => $.detail.concurrency_none)}
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
            onBlur={commit}
            onKeyDown={(event) => {
              if (isImeComposing(event)) return;
              if (event.key === "Enter") {
                event.preventDefault();
                commit();
              }
            }}
            disabled={mutation.isPending}
            aria-label={t(($) => $.detail.machine_limit_title)}
            className="font-mono tabular-nums"
          />
        )}
        <p className="mt-1 text-caption text-muted-foreground">
          {t(($) => $.detail.machine_limit_hint, {
            min: AGENT_MAX_CONCURRENT_TASKS_MIN,
            max: AGENT_MAX_CONCURRENT_TASKS_MAX,
          })}
        </p>
        {data.shared && (
          <p className="mt-0.5 text-caption text-muted-foreground">
            {t(($) => $.detail.machine_limit_shared, {
              count: data.workspaces,
            })}
          </p>
        )}
      </div>
    </ObjectPanelSection>
  );
}
