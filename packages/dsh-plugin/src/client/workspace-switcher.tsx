/**
 * The header's workspace switcher (M-1035).
 *
 * Sits at the start of the tab strip, before the project picker, so the two
 * scopes read in order: which workspace, then which project inside it. Only
 * workspaces the token can read are listed; choosing one re-arms the island's
 * workspace pointer and its per-workspace tabs/project filter.
 */

import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
  WorkspaceAvatar,
  type Workspace,
} from "../fork";

export function WorkspaceSwitcher({
  workspaces,
  workspace,
  onSelect,
}: {
  workspaces: readonly Workspace[];
  workspace: Workspace | null;
  onSelect: (slug: string) => void;
}) {
  if (workspace === null) return null;
  const items = workspaces.map((entry) => ({
    value: entry.slug,
    label: entry.name,
  }));
  return (
    <Select
      items={items}
      value={workspace.slug}
      onValueChange={(value) => {
        if (typeof value === "string" && value !== workspace.slug) onSelect(value);
      }}
    >
      <SelectTrigger
        size="sm"
        className="max-w-[200px] w-fit shrink-0"
        aria-label="Workspace"
        data-workspace-switcher=""
      >
        <WorkspaceAvatar
          name={workspace.name}
          avatarUrl={workspace.avatar_url}
          size="sm"
        />
        <SelectValue>{workspace.name}</SelectValue>
      </SelectTrigger>
      <SelectContent align="start" className="min-w-[240px]">
        <SelectGroup>
          {workspaces.map((entry) => (
            <SelectItem key={entry.id} value={entry.slug}>
              <span className="flex items-center gap-2">
                <WorkspaceAvatar
                  name={entry.name}
                  avatarUrl={entry.avatar_url}
                  size="sm"
                />
                <span className="whitespace-normal break-words">{entry.name}</span>
              </span>
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  );
}
