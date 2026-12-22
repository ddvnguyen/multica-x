"use client";

import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useUpdateThreadPolicy, type MmxThread } from "@multica/core/threads";
import { agentListOptions } from "@multica/core/workspace/queries";
import { useWorkspaceId } from "@multica/core/hooks";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@multica/ui/components/ui/popover";
import { Users } from "@multica/ui/icons";
import { toast } from "sonner";
import { useT } from "../i18n";

/**
 * The Thread trigger policy popover (M-1062): which individual agents and
 * roles an owner/admin may trigger from this thread. Squads are never
 * offered — the server rejects squad ids and blocks @squad mentions in
 * threads regardless. Read-only for non-admin members (can_manage=false).
 */
export function ThreadPolicyPopover({ thread }: { thread: MmxThread }) {
  const { t } = useT("moct");
  const wsId = useWorkspaceId();
  const [open, setOpen] = useState(false);
  const updatePolicy = useUpdateThreadPolicy();

  const { data: agents = [] } = useQuery({
    ...agentListOptions(wsId),
    enabled: open,
  });

  const allowed = useMemo(
    () => new Set(thread.allowed_agent_ids),
    [thread.allowed_agent_ids],
  );

  const toggle = (agentId: string, next: boolean) => {
    const nextAllowed = new Set(allowed);
    if (next) nextAllowed.add(agentId);
    else nextAllowed.delete(agentId);
    updatePolicy.mutate(
      { threadId: thread.id, allowedAgentIds: [...nextAllowed] },
      {
        onError: () => toast.error(t(($) => $.threads.page.save_failed)),
      },
    );
  };

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button type="button" variant="outline" size="sm" className="shrink-0">
            <Users aria-hidden="true" className="size-4" />
            {t(($) => $.threads.page.policy_button)}
          </Button>
        }
      />
      <PopoverContent align="end" className="w-80 p-3">
        <div className="mb-1 text-body font-medium">
          {t(($) => $.threads.page.policy_title)}
        </div>
        <p className="mb-3 text-caption text-muted-foreground">
          {t(($) => $.threads.page.policy_hint)}
        </p>
        {!thread.can_manage && (
          <p className="mb-3 text-caption text-muted-foreground">
            {t(($) => $.threads.page.policy_readonly)}
          </p>
        )}
        <div className="max-h-64 overflow-y-auto">
          {agents.map((agent) => {
            const isRole = agent.subtype === "role";
            const checked = allowed.has(agent.id);
            return (
              <label
                key={agent.id}
                className="flex items-center gap-2 rounded-md px-2 py-1.5 text-body hover:bg-muted/60"
              >
                <Checkbox
                  checked={checked}
                  disabled={!thread.can_manage || updatePolicy.isPending}
                  onCheckedChange={(value) => toggle(agent.id, value === true)}
                />
                <span className="min-w-0 flex-1 truncate">{agent.name}</span>
                {isRole && (
                  <span className="shrink-0 text-caption text-muted-foreground">
                    {t(($) => $.threads.page.role_suffix)}
                  </span>
                )}
              </label>
            );
          })}
          {allowed.size === 0 && (
            <p className="px-2 py-1.5 text-caption text-muted-foreground">
              {t(($) => $.threads.page.policy_empty)}
            </p>
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
}
