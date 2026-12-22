"use client";

import type { MmxThread } from "@multica/core/threads";
import type { Project } from "@multica/core/types";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@multica/ui/components/ui/select";
import { useT } from "../i18n";
import { ThreadPolicyPopover } from "./thread-policy-popover";

/**
 * The Threads header (M-1062): a scope selector switching between the
 * workspace-wide thread ("Workspace", all projects) and any single
 * project thread, plus the trigger-policy popover. Rendered into the
 * IssueDetail breadcrumb leaf via `variant="thread"` + `threadHeader`.
 */
export function ThreadsHeader({
  projects,
  projectId,
  onSelectProject,
  thread,
}: {
  projects: Project[];
  /** Selected project id, or null for the workspace-wide thread. */
  projectId: string | null;
  onSelectProject: (projectId: string | null) => void;
  thread: MmxThread;
}) {
  const { t } = useT("moct");
  const value = projectId ?? "workspace";
  const items = [
    { value: "workspace", label: t(($) => $.threads.page.scope_workspace) },
    ...projects.map((project) => ({ value: project.id, label: project.title })),
  ];
  return (
    <div className="flex min-w-0 items-center gap-2">
      <Select
        items={items}
        value={value}
        onValueChange={(next) =>
          onSelectProject(next === "workspace" ? null : next)
        }
      >
        <SelectTrigger aria-label={t(($) => $.threads.page.scope_label)} className="w-48 shrink-0">
          <SelectValue placeholder={t(($) => $.threads.page.scope_label)} />
        </SelectTrigger>
        <SelectContent alignItemWithTrigger={false}>
          <SelectItem value="workspace">
            {t(($) => $.threads.page.scope_workspace)}
          </SelectItem>
          {projects.map((project) => (
            <SelectItem key={project.id} value={project.id}>
              {project.title}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <ThreadPolicyPopover thread={thread} />
    </div>
  );
}
