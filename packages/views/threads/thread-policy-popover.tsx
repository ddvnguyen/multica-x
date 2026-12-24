"use client";

import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useUpdateThreadPolicy, type MmxThread } from "@multica/core/threads";
import { isAgentRunnable, useAgentRoleTypeEnabled } from "@multica/core/agents";
import { agentListOptions } from "@multica/core/workspace/queries";
import { useWorkspaceId } from "@multica/core/hooks";
import { Button } from "@multica/ui/components/ui/button";
import { Users } from "@multica/ui/icons";
import { toast } from "sonner";
import { ActorAvatar } from "../common/actor-avatar";
import { matchesPinyin } from "../editor/extensions/pinyin-match";
import { useT } from "../i18n";
import {
  PickerEmpty,
  PickerItem,
  PickerSection,
  PropertyPicker,
} from "../issues/components/pickers/property-picker";

/**
 * The Thread trigger policy picker (M-1062): which individual agents and
 * roles an owner/admin may trigger from this thread. Built on the shared
 * `PropertyPicker` so it matches every other MMX picker (search, grouped
 * rows, avatar + check). Archived agents and agents that cannot run
 * (no runtime bound) are never offered. Squads are never offered either —
 * the server rejects squad ids and blocks @squad mentions in threads
 * regardless. Read-only for non-admin members (can_manage=false).
 */
export function ThreadPolicyPopover({ thread }: { thread: MmxThread }) {
  const { t } = useT("moct");
  const wsId = useWorkspaceId();
  const roleTypeEnabled = useAgentRoleTypeEnabled(wsId ?? "");
  const [open, setOpen] = useState(false);
  const [filter, setFilter] = useState("");
  const updatePolicy = useUpdateThreadPolicy();

  const { data: agents = [] } = useQuery({
    ...agentListOptions(wsId),
    enabled: open,
  });

  const allowed = useMemo(
    () => new Set(thread.allowed_agent_ids),
    [thread.allowed_agent_ids],
  );

  const { pickableAgents, pickableRoles } = useMemo(() => {
    const query = filter.trim().toLowerCase();
    const visible = agents.filter(
      (a) =>
        !a.archived_at &&
        isAgentRunnable(a, roleTypeEnabled) &&
        (!query || a.name.toLowerCase().includes(query) || matchesPinyin(a.name, query)),
    );
    return {
      pickableAgents: visible.filter((a) => a.subtype !== "role"),
      pickableRoles: visible.filter((a) => a.subtype === "role"),
    };
  }, [agents, filter, roleTypeEnabled]);

  const toggle = (agentId: string) => {
    const nextAllowed = new Set(allowed);
    if (nextAllowed.has(agentId)) nextAllowed.delete(agentId);
    else nextAllowed.add(agentId);
    // The server rejects archived ids, and their rows are hidden here, so
    // drop them or one archived agent would fail every later save.
    const live = new Set(agents.filter((a) => !a.archived_at).map((a) => a.id));
    updatePolicy.mutate(
      { threadId: thread.id, allowedAgentIds: [...nextAllowed].filter((id) => live.has(id)) },
      {
        onError: () => toast.error(t(($) => $.threads.page.save_failed)),
      },
    );
  };

  const readOnly = !thread.can_manage || updatePolicy.isPending;
  const renderRow = (agent: (typeof pickableAgents)[number]) => (
    <PickerItem
      key={agent.id}
      selected={allowed.has(agent.id)}
      disabled={readOnly}
      onClick={() => toggle(agent.id)}
    >
      <ActorAvatar actorType="agent" actorId={agent.id} size="sm" showStatusDot />
      <span className="truncate">{agent.name}</span>
    </PickerItem>
  );

  return (
    <PropertyPicker
      open={open}
      onOpenChange={setOpen}
      width="w-72"
      align="end"
      searchable
      searchPlaceholder={t(($) => $.threads.page.policy_filter_placeholder)}
      onSearchChange={setFilter}
      triggerRender={
        <Button type="button" variant="outline" size="sm" className="shrink-0" />
      }
      trigger={
        <>
          <Users aria-hidden="true" className="size-4" />
          {t(($) => $.threads.page.policy_button)}
        </>
      }
      header={
        <div className="space-y-1 px-3 py-2 text-caption text-muted-foreground">
          <p>{t(($) => $.threads.page.policy_hint)}</p>
          {!thread.can_manage && <p>{t(($) => $.threads.page.policy_readonly)}</p>}
          {allowed.size === 0 && <p>{t(($) => $.threads.page.policy_empty)}</p>}
        </div>
      }
    >
      {pickableAgents.length === 0 && pickableRoles.length === 0 ? (
        <PickerEmpty />
      ) : (
        <>
          {pickableAgents.length > 0 && (
            <PickerSection label={t(($) => $.threads.page.policy_agents_group)}>
              {pickableAgents.map(renderRow)}
            </PickerSection>
          )}
          {pickableRoles.length > 0 && (
            <PickerSection label={t(($) => $.threads.page.policy_roles_group)}>
              {pickableRoles.map(renderRow)}
            </PickerSection>
          )}
        </>
      )}
    </PropertyPicker>
  );
}
