"use client";

import { useQuery } from "@tanstack/react-query";
import { useCallback, useState } from "react";
import type { Agent, RoleCompositionPreview } from "@multica/core/types";
import {
  isRoleAgent,
  useAgentRoleTypeEnabled,
  useRolePreview,
} from "@multica/core/agents";
import { useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
import { agentListOptions, tierRolesOptions } from "@multica/core/workspace/queries";
import {
  freebuffAccountsOptions,
  runtimeSupportsAccounts,
  type AgentAccountSelection,
} from "@multica/core/runtimes";
import { Switch } from "@multica/ui/components/ui/switch";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@multica/ui/components/ui/alert-dialog";
import { AppLink } from "../../../navigation";
import {
  SettingsCard,
  SettingsRow,
  SettingsSection,
} from "../../../settings/components/settings-layout";
import { useT } from "../../../i18n";
import { AgentAccountField, useAgentAccountOptions } from "../agent-account-field";
import { AgentFreebuffAccountField } from "../agent-freebuff-account-field";

/**
 * Role edit & conversion state for `AgentDetailInspector` (M-499 slice 4, M-567).
 * Flag off = all role queries stay disabled and the form renders as upstream.
 */
export function useAgentInspectorRoleMmx({
  agent,
  canEdit,
  update,
}: {
  agent: Agent;
  canEdit: boolean;
  update: (data: Record<string, unknown>) => Promise<void>;
}) {
  // Nullable workspace: the inspector also renders in tests and hosts without
  // a workspace route — empty fails closed.
  const wsId = useCurrentWorkspace()?.id ?? "";
  const roleTypeEnabled = useAgentRoleTypeEnabled(wsId);
  const showingRole = roleTypeEnabled && isRoleAgent(agent);
  const { data: tierRoles = [] } = useQuery({
    ...tierRolesOptions(wsId),
    enabled: showingRole,
  });
  const rolePreview = useRolePreview(
    agent.id,
    roleTypeEnabled && !isRoleAgent(agent) && !!agent.implements_role_id,
  );

  // M-567: the Agent Type property. Switching is a guarded server-side
  // conversion, so the select opens a confirm instead of writing directly.
  const [pendingType, setPendingType] = useState<"agent" | "role" | null>(null);
  const { data: workspaceAgents = [] } = useQuery({
    ...agentListOptions(wsId),
    enabled: roleTypeEnabled && wsId !== "",
  });
  // Mirrors ListAgentsImplementingRole on the server: live, non-Role agents
  // linking this Role, excluding the Role row itself.
  const implementers = workspaceAgents.filter(
    (candidate) =>
      !isRoleAgent(candidate) &&
      !candidate.archived_at &&
      candidate.implements_role_id === agent.id,
  );
  const requestTypeChange = useCallback(
    (next: string) => {
      const target = next === "role" ? "role" : "agent";
      if (!canEdit || target === (isRoleAgent(agent) ? "role" : "agent")) return;
      setPendingType(target);
    },
    [agent, canEdit],
  );
  const confirmTypeChange = useCallback(() => {
    if (!pendingType) return;
    // The server keeps tier_role (inactive) on Role → Agent and clears the
    // Role link on Agent → Role; the client only need send the target type.
    void update({ subtype: pendingType });
    setPendingType(null);
  }, [pendingType, update]);

  return {
    roleTypeEnabled,
    showingRole,
    tierRoles,
    rolePreview,
    pendingType,
    setPendingType,
    implementers,
    requestTypeChange,
    confirmTypeChange,
  };
}

/** The two opt-ins only the workspace owner can change. */
export function TrustedAutomationSection({
  agent,
  canEdit,
  onUpdate,
}: {
  agent: Agent;
  canEdit: boolean;
  onUpdate: (data: Record<string, unknown>) => Promise<void>;
}) {
  const { t: tMoct } = useT("moct");
  const rows = [
    {
      field: "allow_human_triggered_admin",
      label: tMoct(($) => $.agents.inspector.trusted_automation.admin_label),
      description: tMoct(($) => $.agents.inspector.trusted_automation.admin_desc),
    },
    {
      field: "allow_cross_workspace",
      label: tMoct(($) => $.agents.inspector.trusted_automation.cross_workspace_label),
      description: tMoct(($) => $.agents.inspector.trusted_automation.cross_workspace_desc),
    },
  ] as const;
  return (
    <SettingsSection title={tMoct(($) => $.agents.inspector.trusted_automation.title)}>
      <SettingsCard>
        {rows.map((row) => (
          <SettingsRow key={row.field} label={row.label} description={row.description}>
            <Switch
              checked={agent[row.field] === true}
              disabled={!canEdit}
              aria-label={row.label}
              onCheckedChange={(checked) => void onUpdate({ [row.field]: checked })}
            />
          </SettingsRow>
        ))}
      </SettingsCard>
    </SettingsSection>
  );
}

/** Agent Type select row (Agent vs Agent-Role) gated by `agent_role_type`. */
export function AgentTypeRow({
  showingRole,
  canEdit,
  onRequestTypeChange,
}: {
  showingRole: boolean;
  canEdit: boolean;
  onRequestTypeChange: (next: string) => void;
}) {
  const { t: tMoct } = useT("moct");
  return (
    <SettingsRow
      label={tMoct(($) => $.agents.inspector.prop_type)}
      description={
        showingRole ? tMoct(($) => $.agents.inspector.type_active_note) : undefined
      }
    >
      <select
        aria-label={tMoct(($) => $.agents.inspector.prop_type)}
        value={showingRole ? "role" : "agent"}
        disabled={!canEdit}
        onChange={(event) => onRequestTypeChange(event.target.value)}
        className="max-w-44 truncate rounded-md border bg-background px-2 py-1 text-body"
      >
        <option value="agent">
          {tMoct(($) => $.agents.inspector.type_agent)}
        </option>
        <option value="role">
          {tMoct(($) => $.agents.inspector.type_agent_role)}
        </option>
      </select>
    </SettingsRow>
  );
}

/** Role-specific settings rows (`tier_role` selector + inherited-by list). */
export function AgentRoleSettingsRows({
  agent,
  canEdit,
  roleTypeEnabled,
  tierRoles,
  implementers,
  onUpdate,
}: {
  agent: Agent;
  canEdit: boolean;
  roleTypeEnabled: boolean;
  tierRoles: ReadonlyArray<{ key: string }>;
  implementers: readonly Agent[];
  onUpdate: (data: Record<string, unknown>) => Promise<void>;
}) {
  const { t: tMoct } = useT("moct");
  return (
    <>
      <SettingsRow
        label={tMoct(($) => $.agents.inspector.prop_tier_role)}
        description={tMoct(($) => $.agents.inspector.tier_role_hint)}
      >
        <select
          aria-label={tMoct(($) => $.agents.inspector.prop_tier_role)}
          value={agent.tier_role ?? ""}
          disabled={!canEdit}
          onChange={(event) => {
            void onUpdate({ tier_role: event.target.value || null });
          }}
          className="max-w-44 truncate rounded-md border bg-background px-2 py-1 text-body"
        >
          <option value="">
            {tMoct(($) => $.agents.inspector.tier_role_none)}
          </option>
          {tierRoles.map((entry) => (
            <option key={entry.key} value={entry.key}>
              {entry.key}
            </option>
          ))}
        </select>
      </SettingsRow>
      {roleTypeEnabled ? (
        <SettingsRow
          stacked
          label={tMoct(($) => $.agents.inspector.role_inherited_by)}
          description={tMoct(($) => $.agents.inspector.role_inherited_by_hint)}
        >
          {implementers.length === 0 ? (
            <p className="text-caption text-muted-foreground">
              {tMoct(($) => $.agents.inspector.role_inherited_none)}
            </p>
          ) : (
            <ul className="space-y-1">
              {implementers.map((entry) => (
                <ImplementerSummary key={entry.id} agent={entry} />
              ))}
            </ul>
          )}
        </SettingsRow>
      ) : null}
    </>
  );
}

/** Confirmation dialog for switching an agent between `agent` and `role`. */
export function AgentTypeChangeDialog({
  pendingType,
  implementerCount,
  cancelLabel,
  onClose,
  onConfirm,
}: {
  pendingType: "agent" | "role" | null;
  implementerCount: number;
  cancelLabel: string;
  onClose: () => void;
  onConfirm: () => void;
}) {
  const { t: tMoct } = useT("moct");
  if (!pendingType) return null;
  return (
    <AlertDialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>
            {tMoct(($) => $.agents.inspector.type_change_title)}
          </AlertDialogTitle>
          <AlertDialogDescription>
            {pendingType === "role"
              ? tMoct(($) => $.agents.inspector.type_to_role_confirm)
              : implementerCount > 0
                ? tMoct(($) => $.agents.inspector.type_to_agent_blocked, {
                    count: implementerCount,
                  })
                : tMoct(($) => $.agents.inspector.type_to_agent_confirm)}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{cancelLabel}</AlertDialogCancel>
          <AlertDialogAction
            disabled={pendingType === "agent" && implementerCount > 0}
            onClick={onConfirm}
          >
            {tMoct(($) => $.agents.inspector.save)}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

/**
 * The account row exists only for runtimes that can run accounts. It is its
 * own component so the workspace account query (and the workspace context it
 * needs) is touched only then, and so the row hides together with its field.
 */
export function AgentAccountRow({
  runtimeProvider,
  ...rest
}: {
  runtimeProvider: string | undefined;
  value: AgentAccountSelection;
  disabled: boolean;
  onChange: (next: AgentAccountSelection) => void;
}) {
  if (!runtimeSupportsAccounts(runtimeProvider)) return null;
  return <AgentAccountRowBody runtimeProvider={runtimeProvider} {...rest} />;
}

function AgentAccountRowBody({
  runtimeProvider,
  value,
  disabled,
  onChange,
}: {
  runtimeProvider: string | undefined;
  value: AgentAccountSelection;
  disabled: boolean;
  onChange: (next: AgentAccountSelection) => void;
}) {
  const { t: tMoct } = useT("moct");
  const { selectable } = useAgentAccountOptions(runtimeProvider);
  if (selectable.length === 0 && value.mode === "default") return null;
  return (
    <SettingsRow label={tMoct(($) => $.agents.account_field.label)} size="select-wide">
      <AgentAccountField
        runtimeProvider={runtimeProvider}
        value={value}
        disabled={disabled}
        showLabel={false}
        onChange={onChange}
      />
    </SettingsRow>
  );
}

/**
 * The Freebuff-CLI account row exists only for `freebuff` runtimes. It is its
 * own component so the runtime's accounts query is touched only then, and so
 * the row hides together with its field — same reasoning as the
 * freebuff-desktop account row above, which it mirrors.
 */
export function AgentFreebuffAccountRow({
  runtimeProvider,
  runtimeId,
  value,
  disabled,
  onChange,
}: {
  runtimeProvider: string | undefined;
  runtimeId: string | undefined;
  value: string;
  disabled: boolean;
  onChange: (next: string) => void;
}) {
  const { t: tMoct } = useT("moct");
  const query = useQuery({
    ...freebuffAccountsOptions(runtimeId ?? ""),
    enabled: runtimeProvider === "freebuff" && !!runtimeId,
  });
  const connected = (query.data?.accounts ?? []).filter(
    (a) => a.state === "connected",
  );
  if (connected.length === 0 && !value) return null;
  return (
    <SettingsRow
      label={tMoct(($) => $.agents.freebuff_account_field.label)}
      size="select-wide"
    >
      <AgentFreebuffAccountField
        runtimeProvider={runtimeProvider}
        runtimeId={runtimeId}
        value={value}
        disabled={disabled}
        showLabel={false}
        onChange={onChange}
      />
    </SettingsRow>
  );
}

/**
 * Optional "Implements Role" link for an Agent (M-499 slice 4). Options are
 * the workspace's unarchived Roles; null clears the link. Setting a link
 * needs owner/admin (requireRoleManager gates the write); clearing is the
 * editor's own right.
 */
export function ImplementsRoleRow({
  agent,
  canEdit,
  onUpdate,
}: {
  agent: Agent;
  canEdit: boolean;
  onUpdate: (data: Record<string, unknown>) => Promise<void> | void;
}) {
  const { t: tMoct } = useT("moct");
  const wsId = useCurrentWorkspace()?.id ?? "";
  const { data: agents = [] } = useQuery({
    ...agentListOptions(wsId),
    enabled: wsId !== "",
  });
  const roles = agents.filter(
    (candidate) => isRoleAgent(candidate) && !candidate.archived_at,
  );
  return (
    <SettingsRow
      label={tMoct(($) => $.agents.inspector.prop_implements_role)}
      description={tMoct(($) => $.agents.inspector.implements_role_hint)}
    >
      <select
        aria-label={tMoct(($) => $.agents.inspector.prop_implements_role)}
        value={agent.implements_role_id ?? ""}
        disabled={!canEdit}
        onChange={(event) => {
          const next = event.target.value;
          void onUpdate({ implements_role_id: next || null });
        }}
        className="max-w-44 truncate rounded-md border bg-background px-2 py-1 text-body"
      >
        <option value="">{tMoct(($) => $.agents.inspector.implements_role_none)}</option>
        {roles.map((entry) => (
          <option key={entry.id} value={entry.id}>
            {entry.name}
          </option>
        ))}
      </select>
    </SettingsRow>
  );
}

/**
 * An implementing Agent on the Role page: a link plus the composed view the
 * server would send at claim time. A 403 hides the summary, never partial
 * inherited content; the link itself only names an Agent already listed to
 * the caller.
 */
function ImplementerSummary({ agent }: { agent: Agent }) {
  const { t } = useT("moct");
  const paths = useWorkspacePaths();
  const { data, isError } = useRolePreview(agent.id, true);
  return (
    <li className="text-caption">
      <AppLink
        href={paths.agentDetail(agent.id)}
        className="font-medium text-brand hover:underline"
      >
        {agent.name}
      </AppLink>
      {!isError && data ? (
        <span className="text-muted-foreground">
          {" — "}
          {t(($) => $.agents.inspector.role_inherited_summary, {
            chars: data.instructions.length,
            count: data.skills.length,
          })}
        </span>
      ) : null}
    </li>
  );
}

/**
 * Read-only inherited preview for an implementing Agent: Role instructions
 * first, the Agent's additions after, and the union of both agents' skills.
 * A 403 (caller lost Role access) renders as hidden, never partial content.
 */
export function RolePreviewRow({
  preview,
}: {
  preview: {
    data: RoleCompositionPreview | undefined;
    isLoading: boolean;
    isError: boolean;
  };
}) {
  const { t: tMoct } = useT("moct");
  const { data, isLoading, isError } = preview;
  if (isLoading || isError || !data) return null;
  return (
    <SettingsRow
      stacked
      label={tMoct(($) => $.agents.inspector.role_preview_label)}
      description={
        data.role_name
          ? tMoct(($) => $.agents.inspector.role_preview_hint, { name: data.role_name })
          : undefined
      }
    >
      <div className="space-y-2 rounded-md border bg-muted/30 px-3 py-2 text-body">
        {data.role_instructions ? (
          <p className="whitespace-pre-wrap text-muted-foreground">
            {data.role_instructions}
          </p>
        ) : null}
        {data.agent_instructions ? (
          <p className="whitespace-pre-wrap">{data.agent_instructions}</p>
        ) : null}
        {data.skills.length > 0 ? (
          <ul className="space-y-0.5">
            {data.skills.map((skill) => (
              <li
                key={skill.id}
                className="flex items-center gap-1.5 text-caption"
              >
                <span className="rounded-md bg-muted px-1.5 py-0.5">
                  {skill.source === "role"
                    ? tMoct(($) => $.agents.inspector.role_preview_skill_role)
                    : tMoct(($) => $.agents.inspector.role_preview_skill_agent)}
                </span>
                <span className="truncate">{skill.name}</span>
              </li>
            ))}
          </ul>
        ) : null}
      </div>
    </SettingsRow>
  );
}
