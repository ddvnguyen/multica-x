"use client";

import { useState } from "react";
import type { MemberWithUser, SessionPolicy } from "@multica/core/types";
import { useAuthStore } from "@multica/core/auth";
import { useWorkspaceId } from "@multica/core/hooks";
import { useUpdateRuntime } from "@multica/core/runtimes/mutations";
import { ActorAvatar } from "../../common/actor-avatar";
import { ObjectPanelSection, ObjectProperty } from "../../layout/object-page";
import { useT, useTimeAgo } from "../../i18n";
import type { RuntimeMachine } from "./runtime-machines";
import { runtimeRowLabel } from "./runtime-machines";
import { HealthIcon, ProviderIconStack, shortDaemonId, useHealthLabel } from "./shared";
import { SessionPolicyEditor } from "../../session-policy/session-policy-editor";

const selectClass =
  "h-8 w-full rounded-md border border-input bg-transparent px-2 text-caption focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50";

export function MachinePropertiesPanel({
  machine,
  members,
}: {
  machine: RuntimeMachine;
  members: MemberWithUser[];
}) {
  const { t } = useT("runtimes");
  const { t: tLayout } = useT("layout");
  const { t: tMoct } = useT("moct");
  const healthLabel = useHealthLabel();
  const timeAgo = useTimeAgo();
  const wsId = useWorkspaceId();
  const currentUserId = useAuthStore((state) => state.user?.id);
  const updateRuntime = useUpdateRuntime(wsId);
  const [selectedRuntimeIndex, setSelectedRuntimeIndex] = useState(0);
  const ownerId = machine.runtimes[selectedRuntimeIndex]?.owner_id ?? machine.runtimes[0]?.owner_id ?? null;
  const owner = ownerId
    ? members.find((member) => member.user_id === ownerId) ?? null
    : null;
  const busy = machine.runningCount + machine.queuedCount > 0;
  const daemonShort = shortDaemonId(machine.daemonId);

  const currentMember = currentUserId
    ? members.find((member) => member.user_id === currentUserId)
    : null;
  const isRuntimeOwner = ownerId !== null && currentUserId === ownerId;
  const canEdit =
    currentMember?.role === "owner" ||
    currentMember?.role === "admin" ||
    isRuntimeOwner;
  const runtime = machine.runtimes[selectedRuntimeIndex] ?? machine.runtimes[0] ?? null;

  const handleSave = async (next: SessionPolicy | null) => {
    if (!runtime) return;
    await updateRuntime.mutateAsync({
      runtimeId: runtime.id,
      patch: { session_policy: next },
    });
  };

  return (
    <>
      <ObjectPanelSection title={tLayout(($) => $.object_page.properties)}>
        <ObjectProperty label={t(($) => $.page.columns.status)}>
          <HealthIcon health={machine.health} />
          <span className="truncate">
            {healthLabel(machine.health)}
            {machine.lastSeenAt && machine.health !== "online"
              ? ` · ${timeAgo(machine.lastSeenAt)}`
              : null}
          </span>
        </ObjectProperty>
        <ObjectProperty label={t(($) => $.detail.fact_owner)}>
          {owner ? (
            <>
              <ActorAvatar
                actorType="member"
                actorId={owner.user_id}
                size="xs"
                enableHoverCard
              />
              <span className="truncate">{owner.name}</span>
            </>
          ) : (
            <span className="text-muted-foreground">—</span>
          )}
        </ObjectProperty>
        <ObjectProperty label={t(($) => $.detail.fact_device)}>
          <span className={machine.deviceSummary ? "truncate" : "text-muted-foreground"}>
            {machine.deviceSummary ?? "—"}
          </span>
        </ObjectProperty>
        <ObjectProperty label={t(($) => $.page.columns.harness)}>
          {machine.providerNames.length > 0 ? (
            <ProviderIconStack providers={machine.providerNames} />
          ) : (
            <span className="text-muted-foreground">—</span>
          )}
        </ObjectProperty>
        <ObjectProperty label={t(($) => $.page.columns.workload)}>
          <span className={busy ? "truncate tabular-nums" : "text-muted-foreground"}>
            {busy
              ? t(($) => $.machine.metrics.workload_hint, {
                  running: machine.runningCount,
                  queued: machine.queuedCount,
                })
              : t(($) => $.machine.metrics.workload_idle)}
          </span>
        </ObjectProperty>
        {daemonShort && (
          <ObjectProperty label={t(($) => $.detail.fact_daemon_id)}>
            <span className="truncate font-mono">{daemonShort}</span>
          </ObjectProperty>
        )}
      </ObjectPanelSection>
      {runtime && (
        <ObjectPanelSection title={tMoct(($) => $.runtimes.session_policy.title)}>
          <div className="px-3 py-2 space-y-2">
            {machine.runtimes.length > 1 && (
              <select
                aria-label={t(($) => $.detail.fact_runtime)}
                className={selectClass}
                value={selectedRuntimeIndex}
                onChange={(event) => setSelectedRuntimeIndex(Number(event.target.value))}
              >
                {machine.runtimes.map((rt, index) => (
                  <option key={rt.id} value={index}>
                    {runtimeRowLabel(rt, machine.title)}
                  </option>
                ))}
              </select>
            )}
            <SessionPolicyEditor
              key={runtime.id}
              level={runtime.session_policy ?? null}
              inherited={null}
              provider={runtime.provider}
              canEdit={canEdit}
              onSave={handleSave}
            />
          </div>
        </ObjectPanelSection>
      )}
    </>
  );
}
