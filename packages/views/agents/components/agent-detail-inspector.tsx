"use client";

import { useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type {
  Agent,
  AgentConversationStarter,
  AgentRuntime,
  MemberWithUser,
  RoleCompositionPreview,
} from "@multica/core/types";
import {
  AGENT_DESCRIPTION_MAX_LENGTH,
  AGENT_MAX_CONCURRENT_TASKS_MAX,
  AGENT_MAX_CONCURRENT_TASKS_MIN,
  isRoleAgent,
  useAgentRoleTypeEnabled,
  useRolePreview,
  agentDescriptionLength,
  isAgentDescriptionWithinLimit,
} from "@multica/core/agents";
import { useAuthStore } from "@multica/core/auth";
import { useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
import { agentListOptions, tierRolesOptions } from "@multica/core/workspace/queries";
import {
  accountModelScope,
  accountRequestFields,
  agentAccountSelection,
  freebuffAccountsOptions,
  runtimeSupportsAccounts,
  type AgentAccountSelection,
} from "@multica/core/runtimes";
import { useConfigStore } from "@multica/core/config";
import { getCurrentWsId } from "@multica/core/platform";
import { isImeComposing } from "@multica/core/utils";
import { Input } from "@multica/ui/components/ui/input";
import { Textarea } from "@multica/ui/components/ui/textarea";
import { Switch } from "@multica/ui/components/ui/switch";
import { cn } from "@multica/ui/lib/utils";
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
import { AvatarUploadControl } from "../../common/avatar-upload-control";
import { AppLink } from "../../navigation";
import { useSaveOnLeave } from "../../common/use-save-on-leave";
import {
  SettingsCard,
  SettingsRow,
  SettingsSaveState,
  SettingsSection,
  type SettingsSaveStatus,
} from "../../settings/components/settings-layout";
import { useAutoSave } from "../../settings/components/use-auto-save";
import { useEditedValue } from "../../settings/components/use-edited-value";
import { useServerValue } from "../../settings/components/use-server-value";
import { useT } from "../../i18n";
import { CharCounter } from "./char-counter";
import { ConversationStartersEditor } from "./conversation-starters-editor";
import { NewChatPreview } from "./new-chat-preview";
import { useConversationStartersFocus } from "./use-conversation-starters-focus";
import { ModelPicker } from "./inspector/model-picker";
import { AgentAccountField, useAgentAccountOptions } from "./agent-account-field";
import {
  AgentFreebuffAccountField,
  agentFreebuffAccountId,
  setAgentFreebuffAccountId,
} from "./agent-freebuff-account-field";
import { RuntimePicker } from "./inspector/runtime-picker";
import { AgentPresetEditor } from "./inspector/agent-preset-editor";
import { ThinkingSettingField } from "./inspector/thinking-prop-row";
import { ServiceTierSettingField } from "./inspector/service-tier-setting-field";
import { useExecutionControls } from "./inspector/use-execution-controls";

interface InspectorProps {
  agent: Agent;
  runtime: AgentRuntime | null;
  runtimes: AgentRuntime[];
  members: MemberWithUser[];
  currentUserId: string | null;
  canEdit: boolean;
  onUpdate: (id: string, data: Record<string, unknown>) => Promise<void>;
  /** Rendered last in the form column, below the execution settings. */
  footer?: ReactNode;
}

interface ProfileDraft {
  name: string;
  description: string;
}

function profileDraftsEqual(left: ProfileDraft, right: ProfileDraft) {
  return left.name === right.name && left.description === right.description;
}

// Names are saved trimmed.
function nameMatchesSaved(value: string, saved: string) {
  return value.trim() === saved;
}

function sameString(left: string, right: string) {
  return left === right;
}

function startersEqual(
  left: AgentConversationStarter[],
  right: AgentConversationStarter[],
) {
  return JSON.stringify(left) === JSON.stringify(right);
}

// The server trims each starter.
function startersMatchSaved(
  left: AgentConversationStarter[],
  right: AgentConversationStarter[],
) {
  return (
    left.length === right.length &&
    left.every(
      (item, index) =>
        item.label.trim() === right[index]!.label.trim() &&
        item.prompt.trim() === right[index]!.prompt.trim(),
    )
  );
}

function combinedSaveStatus(
  ...statuses: SettingsSaveStatus[]
): SettingsSaveStatus {
  for (const status of ["error", "saving", "saved"] as const) {
    if (statuses.includes(status)) return status;
  }
  return "idle";
}

/** The two opt-ins only the workspace owner can change. */
function TrustedAutomationSection({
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

/**
 * Full-width General settings form. Every editable value is presented as an
 * explicit field; compact inspector chips are used only through their
 * settings-field variants, where the whole control is a visible click target.
 */
export function AgentDetailInspector({
  agent,
  runtime,
  runtimes,
  members,
  currentUserId,
  canEdit,
  onUpdate,
  footer,
}: InspectorProps) {
  const { t } = useT("agents");
  const { t: ts } = useT("settings");
  const { t: tMoct } = useT("moct");
  const update = useCallback(
    (data: Record<string, unknown>) => onUpdate(agent.id, data),
    [agent.id, onUpdate],
  );
  // Role edit (M-499 slice 4). Flag off = both hooks stay inert and the
  // form renders exactly as today. Nullable workspace: the inspector also
  // renders in tests and hosts without a workspace route — empty fails closed.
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

  // Edits can still be sent after this form is gone: on leaving, and from the
  // save queue. Send them only while the user who made them is still signed
  // in to this agent's workspace.
  const workspaceId = agent.workspace_id;
  const saveEdit = useCallback(
    async (data: Record<string, unknown>) => {
      const sessionUserId = useAuthStore.getState().user?.id ?? null;
      if (
        sessionUserId === null ||
        sessionUserId !== currentUserId ||
        getCurrentWsId() !== workspaceId
      ) {
        throw new Error("The session that made this edit has ended");
      }
      await update(data);
    },
    [currentUserId, update, workspaceId],
  );

  // Compared with what the server holds rather than the cache, which also
  // shows this form's optimistic writes until they land or roll back.
  const serverName = useServerValue(agent.name, sameString);
  const serverDescription = useServerValue(agent.description ?? "", sameString);
  const cachedStarters = useMemo(
    () => agent.conversation_starters ?? [],
    [agent.conversation_starters],
  );
  const serverStarters = useServerValue(cachedStarters, startersMatchSaved);
  const savedStarters = serverStarters.value;

  const nameField = useEditedValue(serverName.value, agent.id, {
    matchesSaved: nameMatchesSaved,
    saving: serverName.saving,
  });
  const descriptionField = useEditedValue(serverDescription.value, agent.id, {
    saving: serverDescription.saving,
  });
  const name = nameField.value;
  const description = descriptionField.value;
  const startersField = useEditedValue(savedStarters, agent.id, {
    isEqual: startersEqual,
    matchesSaved: startersMatchSaved,
    saving: serverStarters.saving,
  });
  const starters = startersField.value;

  const profileDraft = useMemo(
    () => ({ name: name.trim(), description }),
    [description, name],
  );
  const savedProfile = useMemo(
    () => ({ name: serverName.value, description: serverDescription.value }),
    [serverDescription.value, serverName.value],
  );
  const saveProfile = useCallback(
    async (next: ProfileDraft) => {
      // Send only what was edited here, so the rest keeps changes made elsewhere.
      const changes: Partial<ProfileDraft> = {};
      if (nameField.edited) changes.name = next.name;
      if (descriptionField.edited) changes.description = next.description;
      if (Object.keys(changes).length === 0) return;
      const saves = [
        changes.name !== undefined ? serverName.begin(changes.name) : null,
        changes.description !== undefined
          ? serverDescription.begin(changes.description)
          : null,
      ];
      try {
        await saveEdit(changes);
      } catch (error) {
        for (const save of saves) save?.fail();
        throw error;
      }
      for (const save of saves) save?.succeed();
      nameField.markSaved(next.name);
      descriptionField.markSaved(next.description);
    },
    [descriptionField, nameField, saveEdit, serverDescription, serverName],
  );
  const profileAutoSave = useAutoSave({
    value: profileDraft,
    savedValue: savedProfile,
    onSave: saveProfile,
    enabled:
      canEdit &&
      profileDraft.name.length > 0 &&
      isAgentDescriptionWithinLimit(profileDraft.description),
    isEqual: profileDraftsEqual,
  });

  const {
    qoderRuntime,
    canDiscoverRuntimeModels,
    runtimeOptions,
    changeModel,
  } = useExecutionControls({ agent, runtime, runtimes, currentUserId, update });
  const conversationStartersEnabled = useConfigStore(
    (state) => state.agentConversationStartersSupported,
  );
  const showStarters = conversationStartersEnabled;
  const startersComplete = starters.every(
    (item) => item.label.trim() && item.prompt.trim(),
  );
  const saveStarters = useCallback(
    async (next: AgentConversationStarter[]) => {
      const save = serverStarters.begin(next);
      try {
        await saveEdit({ conversation_starters: next });
      } catch (error) {
        save.fail();
        throw error;
      }
      save.succeed();
      startersField.markSaved(next);
    },
    [saveEdit, serverStarters, startersField],
  );
  const startersAutoSave = useAutoSave({
    value: starters,
    savedValue: savedStarters,
    onSave: saveStarters,
    enabled: canEdit && showStarters && startersComplete,
    isEqual: startersMatchSaved,
  });

  // Closing settings, switching sections, going back and leaving the page all
  // unmount this form, so leaving sends the edits still waiting on the
  // debounce. Only the user's own edits can be sent: an untouched or undone
  // field follows what is saved, so the flush has nothing to write.
  const flushProfile = profileAutoSave.flush;
  const flushStarters = startersAutoSave.flush;
  useEffect(
    () => () => {
      flushProfile();
      flushStarters();
    },
    [flushProfile, flushStarters],
  );

  const startersFocus = useConversationStartersFocus(agent.id, showStarters);
  const nameInvalid = name.trim().length === 0;
  // The runtime-native model/thinking/tier clearing lives in the shared
  // execution controls; the account part is the fork's, and it must fire with
  // the same write so the two cannot disagree about which runtime the model
  // and the account belong to.
  const accountSelection = agentAccountSelection(agent);
  const accountScope = accountModelScope(accountSelection);

  return (
    <div className="@container">
      <div className="@4xl:grid @4xl:grid-cols-[minmax(0,1fr)_17.5rem] @4xl:items-start @4xl:gap-8">
        <div className="min-w-0 space-y-8">
          <SettingsSection
            title={t(($) => $.inspector.section_profile)}
            action={
              <SettingsSaveState
                status={combinedSaveStatus(
                  profileAutoSave.status,
                  startersAutoSave.status,
                )}
                savingLabel={ts(($) => $.auto_save.saving)}
                savedLabel={ts(($) => $.auto_save.saved)}
                errorLabel={ts(($) => $.auto_save.failed)}
              />
            }
          >
            <SettingsCard>
              <SettingsRow
                label={t(($) => $.inspector.avatar_label)}
                size="none"
              >
                <div className="flex justify-start sm:justify-end">
                  <AvatarUploadControl
                    variant="agent"
                    value={agent.avatar_url ?? null}
                    name={agent.name}
                    size={56}
                    disabled={!canEdit}
                    onUploaded={(url) => update({ avatar_url: url })}
                    onEmojiSelected={(value) => update({ avatar_url: value })}
                  />
                </div>
              </SettingsRow>

              <SettingsRow
                label={t(($) => $.inspector.name_label)}
                size="text"
              >
                <div>
                  <Input
                    type="text"
                    name="agent-name"
                    autoComplete="off"
                    aria-label={t(($) => $.inspector.name_label)}
                    value={name}
                    onChange={(event) => nameField.edit(event.target.value)}
                    onBlur={profileAutoSave.flush}
                    disabled={!canEdit}
                    aria-invalid={nameInvalid || undefined}
                  />
                  {nameInvalid ? (
                    <p className="mt-1 text-caption text-destructive">
                      {t(($) => $.inspector.rename_required)}
                    </p>
                  ) : null}
                </div>
              </SettingsRow>

              <SettingsRow
                label={t(($) => $.inspector.description_label)}
                size="text"
                align="start"
              >
                <div>
                  <Textarea
                    name="agent-description"
                    autoComplete="off"
                    aria-label={t(($) => $.inspector.description_label)}
                    value={description}
                    onChange={(event) => descriptionField.edit(event.target.value)}
                    onBlur={profileAutoSave.flush}
                    disabled={!canEdit}
                    rows={5}
                    // No maxLength: it counts UTF-16 units and would disagree
                    // with the counter on emoji. Past the limit the counter
                    // turns red and autosave holds off.
                    className="resize-y"
                    placeholder={t(($) => $.inspector.description_placeholder)}
                  />
                  <CharCounter
                    length={agentDescriptionLength(description)}
                    max={AGENT_DESCRIPTION_MAX_LENGTH}
                  />
                </div>
              </SettingsRow>

              {showStarters ? (
                <div
                  ref={startersFocus.ref}
                  className={cn(
                    "scroll-mt-4 transition-shadow duration-500",
                    startersFocus.focused && "ring-2 ring-inset ring-brand/50",
                  )}
                >
                  <SettingsRow
                    label={t(($) => $.conversation_starters.label)}
                    description={t(($) => $.conversation_starters.hint)}
                    size="text"
                    align="start"
                  >
                    <ConversationStartersEditor
                      value={starters}
                      onChange={startersField.edit}
                      disabled={!canEdit}
                    />
                  </SettingsRow>
                </div>
              ) : null}
            </SettingsCard>
          </SettingsSection>

          <SettingsSection
            title={t(($) => $.inspector.section_execution)}
            description={
              showingRole
                ? tMoct(($) => $.agents.inspector.role_execution_note)
                : qoderRuntime ? t(($) => $.inspector.qoder_execution_note) : undefined
            }
          >
            <SettingsCard>
              {roleTypeEnabled ? (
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
                    onChange={(event) => requestTypeChange(event.target.value)}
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
              ) : null}
              {showingRole ? (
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
                    void update({ tier_role: event.target.value || null });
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
              ) : (
              <>
              {roleTypeEnabled ? (
              <ImplementsRoleRow
                agent={agent}
                canEdit={canEdit}
                onUpdate={update}
              />
              ) : null}
              {roleTypeEnabled && agent.implements_role_id ? (
              <RolePreviewRow preview={rolePreview} />
              ) : null}
              <>
              <SettingsRow
                label={t(($) => $.inspector.prop_runtime)}
                size="select-wide"
              >
                <RuntimePicker
                  variant="field"
                  showLabel={false}
                  value={agent.runtime_id}
                  runtimes={runtimeOptions}
                  members={members}
                  currentUserId={currentUserId}
                  canEdit={canEdit && !qoderRuntime}
                  onChange={(id) =>
                    update({
                      runtime_id: id,
                      model: "",
                      thinking_level: "",
                      service_tier: "",
                      ...(accountSelection.mode !== "default" &&
                      !runtimeSupportsAccounts(runtimes.find((r) => r.id === id)?.provider)
                        ? accountRequestFields({ mode: "default", accountId: "" })
                        : {}),
                    })
                  }
                />
              </SettingsRow>
              {qoderRuntime ? null : (
                <>
                  <AgentAccountRow
                    runtimeProvider={runtime?.provider}
                    value={accountSelection}
                    disabled={!canEdit}
                    onChange={(next) => update(accountRequestFields(next))}
                  />
                  <AgentFreebuffAccountRow
                    runtimeProvider={runtime?.provider}
                    runtimeId={agent.runtime_id}
                    value={agentFreebuffAccountId(agent.runtime_config)}
                    disabled={!canEdit}
                    onChange={(next) =>
                      update({
                        runtime_config: setAgentFreebuffAccountId(
                          agent.runtime_config,
                          next,
                        ),
                      })
                    }
                  />
                  <SettingsRow
                    label={t(($) => $.inspector.prop_model)}
                    size="select-wide"
                  >
                    <ModelPicker
                      variant="field"
                      showLabel={false}
                      runtimeId={agent.runtime_id}
                      runtimeOnline={canDiscoverRuntimeModels}
                      value={agent.model ?? ""}
                      canEdit={canEdit}
                      account={accountScope}
                      onChange={changeModel}
                    />
                  </SettingsRow>
                  <ThinkingSettingField
                    label={t(($) => $.inspector.prop_thinking)}
                    runtimeId={agent.runtime_id}
                    runtimeOnline={canDiscoverRuntimeModels}
                    provider={runtime?.provider ?? ""}
                    model={agent.model ?? ""}
                    value={agent.thinking_level ?? ""}
                    canEdit={canEdit}
                    onChange={(thinkingLevel) =>
                      update({ thinking_level: thinkingLevel })
                    }
                  />
                  <ServiceTierSettingField
                    label={t(($) => $.inspector.prop_speed)}
                    runtimeId={agent.runtime_id}
                    runtimeOnline={canDiscoverRuntimeModels}
                    provider={runtime?.provider ?? ""}
                    model={agent.model ?? ""}
                    value={agent.service_tier ?? ""}
                    canEdit={canEdit}
                    onChange={(serviceTier) =>
                      update({ service_tier: serviceTier })
                    }
                  />
                </>
              )}
                </>
                </>
              )}
              {/* M-545: a Role keeps its instructions — only its execution
                  (runtime, model, tier, concurrency) is tier-owned. */}
              <AgentPresetEditor agentId={agent.id} canEdit={canEdit} />
              {showingRole ? null : (
              <SettingsRow
                label={t(($) => $.inspector.prop_concurrency)}
                size="select-wide"
              >
                <ConcurrencyField
                  value={agent.max_concurrent_tasks}
                  canEdit={canEdit}
                  onSave={(next) => update({ max_concurrent_tasks: next })}
                />
              </SettingsRow>
              )}
            </SettingsCard>
          </SettingsSection>

          {members.some((m) => m.user_id === currentUserId && m.role === "owner") ? (
            <TrustedAutomationSection agent={agent} canEdit={canEdit} onUpdate={update} />
          ) : null}

          {footer}
        </div>

        <SettingsSection
          title={t(($) => $.conversation_starters.preview_label)}
          className="hidden @4xl:sticky @4xl:top-0 @4xl:block"
        >
          <NewChatPreview
            name={name.trim() || agent.name}
            description={description}
            avatarUrl={agent.avatar_url ?? null}
            starters={showStarters ? starters : []}
          />
        </SettingsSection>
      </div>
      {pendingType ? (
        <AlertDialog
          open
          onOpenChange={(open) => {
            if (!open) setPendingType(null);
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
                  : implementers.length > 0
                    ? tMoct(($) => $.agents.inspector.type_to_agent_blocked, {
                        count: implementers.length,
                      })
                    : tMoct(($) => $.agents.inspector.type_to_agent_confirm)}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>
                {t(($) => $.inspector.cancel)}
              </AlertDialogCancel>
              <AlertDialogAction
                disabled={pendingType === "agent" && implementers.length > 0}
                onClick={confirmTypeChange}
              >
                {tMoct(($) => $.agents.inspector.save)}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      ) : null}
    </div>
  );
}

/**
 * The account row exists only for runtimes that can run accounts. It is its
 * own component so the workspace account query (and the workspace context it
 * needs) is touched only then, and so the row hides together with its field.
 */
function AgentAccountRow({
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
function AgentFreebuffAccountRow({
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

function ConcurrencyField({
  value,
  canEdit,
  onSave,
}: {
  value: number;
  canEdit: boolean;
  onSave: (next: number) => Promise<void>;
}) {
  const { t } = useT("agents");
  const [draft, setDraft] = useState(String(value));
  const inputRef = useRef<HTMLInputElement>(null);
  useSaveOnLeave(() => inputRef.current?.blur());

  useEffect(() => setDraft(String(value)), [value]);

  const commit = () => {
    const next = Number(draft);
    if (
      !Number.isInteger(next) ||
      next < AGENT_MAX_CONCURRENT_TASKS_MIN ||
      next > AGENT_MAX_CONCURRENT_TASKS_MAX
    ) {
      setDraft(String(value));
      return;
    }
    if (next !== value) void onSave(next);
  };

  return (
    <div>
      <Input
        ref={inputRef}
        id="agent-concurrency"
        type="number"
        name="agent-concurrency"
        autoComplete="off"
        inputMode="numeric"
        min={AGENT_MAX_CONCURRENT_TASKS_MIN}
        max={AGENT_MAX_CONCURRENT_TASKS_MAX}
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
        disabled={!canEdit}
        aria-label={t(($) => $.inspector.prop_concurrency)}
        className="font-mono tabular-nums"
      />
      <p className="mt-1 text-caption text-muted-foreground">
        {t(($) => $.pickers.concurrency_range, {
          min: AGENT_MAX_CONCURRENT_TASKS_MIN,
          max: AGENT_MAX_CONCURRENT_TASKS_MAX,
        })}
      </p>
    </div>
  );
}

/**
 * Optional "Implements Role" link for an Agent (M-499 slice 4). Options are
 * the workspace's unarchived Roles; null clears the link. Setting a link
 * needs owner/admin (requireRoleManager gates the write); clearing is the
 * editor's own right.
 */
function ImplementsRoleRow({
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
function RolePreviewRow({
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
