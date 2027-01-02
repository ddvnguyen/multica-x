"use client";

import { isImeComposing } from "@multica/core/utils";
import { useEffect, useMemo, useState } from "react";
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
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
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@multica/ui/components/ui/popover";
import { Switch } from "@multica/ui/components/ui/switch";
import {
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
} from "@multica/ui/components/ui/tabs";
import { Loader2, Plus, X } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { ApiError, clientErrorMessage } from "@multica/core/api";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useCurrentMember } from "@multica/core/permissions";
import {
  memberListOptions,
  modelTierMembersOptions,
  modelTiersOptions,
  tierRolesOptions,
} from "@multica/core/workspace/queries";
import {
  useClearModelTierCooldown,
  useCreateModelTier,
  useCreateModelTierMember,
  useCreateTierRole,
  useDeleteModelTier,
  useDeleteModelTierMember,
  useDeleteTierRole,
  useReorderModelTiers,
  useRenameTierRole,
  useUpdateModelTier,
  useUpdateModelTierMember,
} from "@multica/core/workspace/mutations";
import {
  runtimeListOptions,
  runtimeModelsOptions,
} from "@multica/core/runtimes";
import type {
  AgentRuntime,
  MemberWithUser,
  ModelTier,
  ModelTierInput,
  ModelTierMember,
  ModelTierMemberInput,
  TierRole,
} from "@multica/core/types";
import { useT } from "../../i18n";

// M-1330: fork-owned Auto-suggestion fields on the tiers API response.
type MmxModelTier = ModelTier & {
  suggested_min_difficulty?: number;
  empirical_quality?: number | null;
  empirical_runs?: number;
};
import { InheritanceTab } from "./inheritance-tab";
import { RuntimePicker } from "../../agents/components/inspector/runtime-picker";
import { ModelPicker } from "../../agents/components/inspector/model-picker";
import { ThinkingPicker } from "../../agents/components/inspector/thinking-picker";
import { findModelCapabilityEntry } from "../../agents/components/inspector/model-capability";
import {
  memberAfterModelChange,
  memberAfterRuntimeChange,
  providerForMember,
  thinkingLevelsForMember,
} from "./tier-member-options";
import {
  SettingsCard,
  SettingsReadOnlyNotice,
  SettingsSection,
  SettingsTab,
} from "./settings-layout";

/**
 * Workspace tier profiles (M-350, M-481). A tier is a profile — index, roles,
 * quality, quota kinds, auto-pick, context ceiling — plus one or more ordered
 * (runtime, model) members. The resolver picks the tier by idx, then its first
 * available member, so a rate limit on one runtime only cools that member.
 */

/** Existing member positions stay far below this; new rows park here first. */
const POSITION_SCRATCH_GAP = 1000;

/**
 * `HH:MM` in the viewer's own clock for a cooldown deadline (M-352/M-481), or
 * null when it is not cooling. The server sends an absolute timestamp; an
 * already-expired one renders nothing, since the resolver has the row back at
 * its very next pass and a stale label would be misleading.
 */
function cooldownClock(until?: string): string | null {
  if (!until) return null;
  const at = new Date(until);
  if (Number.isNaN(at.getTime()) || at.getTime() <= Date.now()) return null;
  const hours = String(at.getHours()).padStart(2, "0");
  const minutes = String(at.getMinutes()).padStart(2, "0");
  return `${hours}:${minutes}`;
}

function TierMemberChip({
  member,
  tierId,
}: {
  member: ModelTierMember;
  tierId: string;
}) {
  const { t } = useT("moct");
  const cooling = cooldownClock(member.cooldown_until);
  return (
    <span
      data-testid={`tier-member-${tierId}-${member.id}`}
      title={
        cooling
          ? t(($) => $.settings.tiers.member_cooling_until, { time: cooling })
          : [
              member.runtime_id
                ? null
                : t(($) => $.settings.tiers.member_unbound),
              member.thinking_level || null,
              `×${member.provider_slots}`,
            ]
              .filter(Boolean)
              .join(" · ")
      }
      className={[
        "inline-flex max-w-full items-center gap-1 rounded-full border border-surface-border px-2 py-0.5 text-caption",
        member.enabled ? "" : "opacity-60 line-through",
        cooling ? "text-muted-foreground" : "",
      ].join(" ")}
    >
      <span className="truncate">
        {member.provider} · {member.model}
      </span>
      {cooling && (
        <span
          aria-hidden
          className="size-1.5 shrink-0 rounded-full bg-warning"
        />
      )}
    </span>
  );
}

function TierRow({
  tier,
  role,
  members,
  membersLoading,
  position,
  total,
  canManage,
  onEdit,
  onDelete,
  onClearCooldown,
  onApplySuggestion,
  onMove,
  movePending,
  clearPending,
  applyPending,
}: {
  tier: MmxModelTier;
  role: string;
  members: ModelTierMember[];
  membersLoading: boolean;
  position: number;
  total: number;
  canManage: boolean;
  onEdit: () => void;
  onDelete: () => void;
  onClearCooldown: () => void;
  onApplySuggestion: () => void;
  onMove: (direction: -1 | 1) => void;
  movePending: boolean;
  clearPending: boolean;
  applyPending?: boolean;
}) {
  const { t } = useT("moct");
  const coolingUntil = cooldownClock(tier.cooldown_until);
  const roleSetting = tier.role_settings?.find((setting) => setting.role === role);
  // M-1330: 0 = Auto; older backends omit the field, which is also Auto.
  const minDifficulty = roleSetting?.min_difficulty ?? 0;
  const suggestedMinDifficulty = tier.suggested_min_difficulty;
  const costModelLabel =
    tier.cost_model === "hour_quota"
      ? t(($) => $.settings.tiers.cost_model_hour)
      : tier.cost_model === "local_power"
        ? t(($) => $.settings.tiers.cost_model_local)
        : t(($) => $.settings.tiers.cost_model_token);
  // The tier row mirrors one member; another member of the same tier can be
  // cooling alone, so the clear action must follow the members too (M-772).
  const anyCooling =
    coolingUntil !== null ||
    members.some((member) => cooldownClock(member.cooldown_until) !== null);
  // Older backends omit auto_pick; `manual_only` is its complement.
  const autoPick =
    tier.role_settings?.find((setting) => setting.role === role)?.auto_pick ??
    tier.auto_pick ??
    !tier.manual_only;
  // M-493: show which models share this tier profile next to its metadata,
  // so the list no longer looks like one model per tier.
  const modelSummary = [...new Set(members.map((member) => member.model).filter(Boolean))].join(", ");
  return (
    <li
      data-testid={`tier-row-${tier.id}`}
      className="flex min-w-0 items-start gap-3 px-4 py-3"
    >
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
          <span className="truncate font-medium">{tier.name}</span>
          {!tier.enabled && (
            <Badge variant="secondary">{t(($) => $.settings.tiers.disabled_badge)}</Badge>
          )}
          {autoPick ? (
            <Badge
              variant="outline"
              data-testid={`tier-auto-pick-${tier.id}`}
              title={t(($) => $.settings.tiers.auto_pick_hint)}
            >
              {t(($) => $.settings.tiers.auto_pick_badge)}
            </Badge>
          ) : (
            <Badge
              variant="outline"
              data-testid={`tier-auto-pick-${tier.id}`}
              title={t(($) => $.settings.tiers.manual_hint)}
            >
              {t(($) => $.settings.tiers.auto_pick_badge_manual)}
            </Badge>
          )}
          {autoPick && (tier.quality == null || tier.cost == null) && (
            <Badge
              variant="outline"
              className="text-warning"
              data-testid={`tier-unrated-${tier.id}`}
              title={t(($) => $.settings.tiers.unrated_hint)}
            >
              {t(($) => $.settings.tiers.unrated_badge)}
            </Badge>
          )}
          {suggestedMinDifficulty !== undefined && (
            <Badge
              variant="outline"
              data-testid={`tier-suggested-min-difficulty-${tier.id}`}
              title={t(($) => $.settings.tiers.recommended_badge_hint)}
            >
              {t(($) => $.settings.tiers.recommended_badge, {
                level: suggestedMinDifficulty,
              })}
            </Badge>
          )}
          {(tier.roles ?? []).length === 0 && (
            <Badge variant="secondary">
              {t(($) => $.settings.tiers.unconfigured_badge)}
            </Badge>
          )}
          {coolingUntil && (
            <Badge
              variant="outline"
              data-testid={`tier-cooldown-${tier.id}`}
              title={t(($) => $.settings.tiers.cooling_down_hint)}
            >
              {t(($) => $.settings.tiers.cooling_down_until, { time: coolingUntil })}
            </Badge>
          )}
        </div>
        <span className="truncate text-caption text-muted-foreground">
          {typeof tier.quality === "number" ? `Q${tier.quality}` : ""}
          {typeof tier.empirical_quality === "number"
            ? ` · ${t(($) => $.settings.tiers.empirical_quality_readout, {
                quality: tier.empirical_quality,
                runs: tier.empirical_runs ?? 0,
              })}`
            : ""}
          {(tier.roles ?? []).length > 0
            ? ` · ${(tier.roles ?? []).join(", ")}`
            : ""}
          {` · ${costModelLabel}`}
          {tier.quota_kinds.length > 0
            ? ` · ${tier.quota_kinds.length}× quota`
            : ""}
          {modelSummary ? ` · ${modelSummary}` : ""}
        </span>
        <div
          data-testid={`tier-members-${tier.id}`}
          className="flex min-w-0 flex-wrap items-center gap-1"
        >
          {membersLoading ? (
            <span className="text-caption text-faint-foreground">…</span>
          ) : members.length === 0 ? (
            <span
              data-testid={`tier-no-members-${tier.id}`}
              className="text-caption text-muted-foreground"
            >
              {t(($) => $.settings.tiers.members_empty)}
            </span>
          ) : (
            members.map((member) => (
              <TierMemberChip
                key={member.id}
                member={member}
                tierId={tier.id}
              />
            ))
          )}
        </div>
      </div>
      {canManage && (
        <div className="flex shrink-0 items-center gap-1">
          <Button
            variant="ghost"
            size="sm"
            disabled={position === 0 || movePending}
            onClick={() => onMove(-1)}
            aria-label={t(($) => $.settings.tiers.move_up, { name: tier.name })}
          >
            ↑
          </Button>
          <Button
            variant="ghost"
            size="sm"
            disabled={position === total - 1 || movePending}
            onClick={() => onMove(1)}
            aria-label={t(($) => $.settings.tiers.move_down, { name: tier.name })}
          >
            ↓
          </Button>
          {anyCooling && (
            <Button
              variant="ghost"
              size="sm"
              data-testid={`tier-clear-cooldown-${tier.id}`}
              title={t(($) => $.settings.tiers.clear_cooldown_hint)}
              disabled={clearPending}
              onClick={onClearCooldown}
            >
              {t(($) => $.settings.tiers.clear_cooldown_action)}
            </Button>
          )}
          {suggestedMinDifficulty !== undefined &&
            minDifficulty !== suggestedMinDifficulty && (
              <Button
                variant="outline"
                size="sm"
                data-testid={`tier-apply-suggestion-${tier.id}`}
                disabled={applyPending}
                onClick={onApplySuggestion}
              >
                {t(($) => $.settings.tiers.apply_suggestion_action)}
              </Button>
            )}
          <Button variant="ghost" size="sm" onClick={onEdit}>
            {t(($) => $.settings.tiers.edit_action)}
          </Button>
          <Button variant="ghost" size="sm" onClick={onDelete}>
            {t(($) => $.settings.tiers.remove_action)}
          </Button>
        </div>
      )}
    </li>
  );
}

/**
 * The registry seeds these for every workspace (M-497); a workspace that has
 * none yet still opens on the three classic tabs instead of an empty list.
 */
const FALLBACK_TIER_ROLES = ["architect", "management", "engineer"] as const;

/** Same key shape the server enforces for a registry entry. */
const TIER_ROLE_KEY_PATTERN = /^[a-z0-9][a-z0-9-]{0,39}$/;

/** The server's machine-readable error code, when it sent one. */
function apiErrorCode(error: unknown): string {
  if (!(error instanceof ApiError)) return "";
  const code = (error.body as { code?: unknown } | null)?.code;
  return typeof code === "string" ? code : "";
}

/**
 * Workspace role registry editor (M-543). Roles are free workspace-defined
 * slugs; the Tiers tab builds one tab per registry entry and the tier dialog's
 * role picker reads the same list. Owner/admin only, like the tier writes.
 */
function TierRolesDialog({
  wsId,
  roles,
  roleLabel,
  onClose,
}: {
  wsId: string;
  roles: TierRole[];
  roleLabel: (key: string) => string;
  onClose: () => void;
}) {
  const { t } = useT("moct");
  const createRole = useCreateTierRole(wsId);
  const renameRole = useRenameTierRole(wsId);
  const deleteRole = useDeleteTierRole(wsId);
  const [newKey, setNewKey] = useState("");
  const [renaming, setRenaming] = useState<string | null>(null);
  const [renameValue, setRenameValue] = useState("");
  const [deleting, setDeleting] = useState<string | null>(null);
  const [keyError, setKeyError] = useState("");
  const [error, setError] = useState("");
  const pending =
    createRole.isPending || renameRole.isPending || deleteRole.isPending;

  const handleCreate = async () => {
    setError("");
    setKeyError("");
    const key = newKey.trim().toLowerCase();
    if (!TIER_ROLE_KEY_PATTERN.test(key)) {
      setKeyError(t(($) => $.settings.tiers.role_key_invalid));
      return;
    }
    try {
      await createRole.mutateAsync(key);
      setNewKey("");
    } catch (e) {
      setKeyError(
        e instanceof ApiError && e.status === 409
          ? t(($) => $.settings.tiers.role_exists)
          : t(($) => $.settings.tiers.role_save_failed),
      );
    }
  };

  const handleRename = async (key: string) => {
    setError("");
    const next = renameValue.trim().toLowerCase();
    if (!TIER_ROLE_KEY_PATTERN.test(next)) {
      setError(t(($) => $.settings.tiers.role_key_invalid));
      return;
    }
    if (next === key) {
      setRenaming(null);
      return;
    }
    try {
      await renameRole.mutateAsync({ key, newKey: next });
      setRenaming(null);
    } catch (e) {
      setError(
        e instanceof ApiError && e.status === 409
          ? t(($) => $.settings.tiers.role_exists)
          : t(($) => $.settings.tiers.role_save_failed),
      );
    }
  };

  const handleDelete = async (key: string) => {
    setError("");
    try {
      await deleteRole.mutateAsync(key);
      setDeleting(null);
      toast.success(t(($) => $.settings.tiers.role_deleted_toast));
    } catch (e) {
      if (apiErrorCode(e) === "role_in_use") {
        setError(t(($) => $.settings.tiers.role_in_use));
        return;
      }
      setError(t(($) => $.settings.tiers.role_save_failed));
    }
  };

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent data-testid="tier-roles-dialog" className="sm:max-w-[520px]">
        <DialogHeader>
          <DialogTitle>{t(($) => $.settings.tiers.roles_dialog_title)}</DialogTitle>
        </DialogHeader>
        <p className="text-caption text-muted-foreground">
          {t(($) => $.settings.tiers.roles_dialog_description)}
        </p>
        <ul className="divide-y rounded-md border">
          {roles.length === 0 ? (
            <li className="px-3 py-3 text-body text-muted-foreground">
              {t(($) => $.settings.tiers.roles_empty)}
            </li>
          ) : (
            roles.map((entry) => (
              <li
                key={entry.key}
                data-testid={`tier-role-row-${entry.key}`}
                className="flex items-center justify-between gap-2 px-3 py-2"
              >
                {renaming === entry.key ? (
                  <div className="flex flex-1 items-center gap-2">
                    <Input
                      autoFocus
                      value={renameValue}
                      aria-label={t(($) => $.settings.tiers.role_rename_input)}
                      data-testid="tier-role-rename-input"
                      onChange={(e) => setRenameValue(e.target.value)}
                      onKeyDown={(e) => {
                        if (isImeComposing(e)) return;
                        if (e.key === "Enter") void handleRename(entry.key);
                      }}
                    />
                    <Button
                      size="sm"
                      disabled={pending}
                      onClick={() => void handleRename(entry.key)}
                    >
                      {t(($) => $.settings.tiers.role_save)}
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={pending}
                      onClick={() => setRenaming(null)}
                    >
                      {t(($) => $.settings.tiers.cancel)}
                    </Button>
                  </div>
                ) : deleting === entry.key ? (
                  <div className="flex flex-1 items-center justify-between gap-2">
                    <p className="text-body">
                      {t(($) => $.settings.tiers.role_delete_confirm, {
                        name: roleLabel(entry.key),
                      })}
                    </p>
                    <div className="flex shrink-0 items-center gap-1">
                      <Button
                        size="sm"
                        variant="destructive"
                        data-testid="tier-role-delete-confirm"
                        disabled={pending}
                        onClick={() => void handleDelete(entry.key)}
                      >
                        {t(($) => $.settings.tiers.remove_action)}
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        disabled={pending}
                        onClick={() => setDeleting(null)}
                      >
                        {t(($) => $.settings.tiers.cancel)}
                      </Button>
                    </div>
                  </div>
                ) : (
                  <>
                    <div className="min-w-0">
                      <p className="truncate text-body font-medium">
                        {roleLabel(entry.key)}
                      </p>
                      <p className="truncate text-caption text-muted-foreground">
                        {entry.key}
                      </p>
                    </div>
                    <div className="flex shrink-0 items-center gap-1">
                      <Button
                        size="sm"
                        variant="ghost"
                        aria-label={t(($) => $.settings.tiers.role_rename, {
                          name: roleLabel(entry.key),
                        })}
                        disabled={pending}
                        onClick={() => {
                          setRenaming(entry.key);
                          setRenameValue(entry.key);
                        }}
                      >
                        {t(($) => $.settings.tiers.role_rename_action)}
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        aria-label={t(($) => $.settings.tiers.role_tag_remove, {
                          name: roleLabel(entry.key),
                        })}
                        disabled={pending}
                        onClick={() => setDeleting(entry.key)}
                      >
                        {t(($) => $.settings.tiers.remove_action)}
                      </Button>
                    </div>
                  </>
                )}
              </li>
            ))
          )}
        </ul>
        <div className="flex items-end gap-2">
          <div className="flex-1 space-y-1.5">
            <Label htmlFor="tier-role-new">{t(($) => $.settings.tiers.role_add)}</Label>
            <Input
              id="tier-role-new"
              data-testid="tier-role-new"
              value={newKey}
              placeholder={t(($) => $.settings.tiers.role_key_placeholder)}
              onChange={(e) => setNewKey(e.target.value)}
              onKeyDown={(e) => {
                if (isImeComposing(e)) return;
                if (e.key === "Enter") void handleCreate();
              }}
            />
            {keyError && (
              <p className="text-caption text-destructive">{keyError}</p>
            )}
          </div>
          <Button disabled={pending} onClick={() => void handleCreate()}>
            {t(($) => $.settings.tiers.role_add)}
          </Button>
        </div>
        {error && <p className="text-body text-destructive">{error}</p>}
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            {t(($) => $.settings.tiers.cancel)}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function TiersTab() {
  const { t } = useT("moct");
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const { role } = useCurrentMember(wsId);
  const canManage = role === "owner" || role === "admin";

  // Tabs come from the workspace's role registry (M-498), so a custom role a
  // tier registered opens its own tab without a code change.
  const rolesQuery = useQuery(tierRolesOptions(wsId));
  const roles = useMemo(() => {
    const keys = (rolesQuery.data ?? []).map((entry) => entry.key);
    return keys.length > 0 ? keys : [...FALLBACK_TIER_ROLES];
  }, [rolesQuery.data]);
  const [selectedRole, setSelectedRole] = useState<string | null>(null);
  // A renamed or deleted role falls back to the first tab rather than to a
  // tab that no longer exists.
  const activeRole =
    selectedRole && roles.includes(selectedRole) ? selectedRole : roles[0]!;
  const roleLabels = useMemo<Record<string, string>>(
    () => ({
      architect: t(($) => $.settings.tiers.role_architect),
      management: t(($) => $.settings.tiers.role_management),
      engineer: t(($) => $.settings.tiers.role_engineer),
    }),
    [t],
  );
  const roleLabel = (key: string) => roleLabels[key] ?? key;

  // Only this tab's tiers, in this role's own order: a tier in two roles
  // appears in both tabs, each with its own reorder arrows.
  const tiersQuery = useQuery(modelTiersOptions(wsId, activeRole));
  const createTier = useCreateModelTier(wsId);
  const updateTier = useUpdateModelTier(wsId);
  const deleteTier = useDeleteModelTier(wsId);
  const reorderTiers = useReorderModelTiers(wsId);
  const createMember = useCreateModelTierMember(wsId);
  const updateMember = useUpdateModelTierMember(wsId);
  const deleteMember = useDeleteModelTierMember(wsId);
  const clearCooldown = useClearModelTierCooldown(wsId);

  const tiers = useMemo(() => tiersQuery.data ?? [], [tiersQuery.data]);

  // One cached member query per visible tier: the list payload carries the
  // profile, and M-481 shows each tier's members as chips.
  const memberQueries = useQueries({
    queries: tiers.map((tier) => modelTierMembersOptions(wsId, tier.id)),
  });
  const membersByTier = useMemo(() => {
    const map = new Map<
      string,
      { members: ModelTierMember[]; loading: boolean }
    >();
    tiers.forEach((tier, index) => {
      const query = memberQueries[index];
      map.set(tier.id, {
        members: query?.data ?? [],
        loading: Boolean(query?.isLoading),
      });
    });
    return map;
  }, [tiers, memberQueries]);

  const [rolesOpen, setRolesOpen] = useState(false);
  const [editorOpen, setEditorOpen] = useState(false);
  const [editingTier, setEditingTier] = useState<ModelTier | null>(null);
  // The tab "Add tier" was pressed on: the new tier starts in that role.
  const [editorRole, setEditorRole] = useState<string>(roles[0]!);
  const [deletingTier, setDeletingTier] = useState<ModelTier | null>(null);
  const [resetAutoOpen, setResetAutoOpen] = useState(false);

  const openEditor = (tier: ModelTier | null) => {
    setEditingTier(tier);
    setEditorRole(activeRole);
    setEditorOpen(true);
  };

  // M-772: the explicit re-check. No provider probe exists, so this clears the
  // deadline and lets the next dispatch try; a still-exhausted quota re-arms
  // the cooldown on failure, which the toast copy makes explicit.
  const handleClearCooldown = (tier: ModelTier) => {
    clearCooldown.mutate(tier.id, {
      onSuccess: () => toast.success(t(($) => $.settings.tiers.cleared_toast)),
      onError: () => toast.error(t(($) => $.settings.tiers.clear_failed_toast)),
    });
  };

  // M-1330: one-click apply of the recommended min_difficulty for the active
  // role, preserving every other role's stored settings. The update endpoint
  // rewrites the whole role_settings list, so the other rows ride along.
  const handleApplySuggestion = async (tier: MmxModelTier) => {
    const suggested = tier.suggested_min_difficulty;
    if (suggested === undefined) return;
    const existing = tier.role_settings ?? [];
    const roleSettings = (tier.roles ?? []).map((role, index) => {
      const setting = existing.find((entry) => entry.role === role);
      return {
        role,
        auto_pick: setting?.auto_pick ?? tier.auto_pick ?? true,
        idx: setting?.idx ?? index,
        min_difficulty:
          role === activeRole
            ? suggested
            : (setting?.min_difficulty ?? 0),
      };
    });
    if (roleSettings.length === 0) return;
    try {
      await updateTier.mutateAsync({
        tierId: tier.id,
        role_settings: roleSettings,
      });
      toast.success(
        t(($) => $.settings.tiers.suggestion_applied_toast, { level: suggested }),
      );
    } catch {
      toast.error(t(($) => $.settings.tiers.save_failed_toast));
    }
  };

  // M-1330: reset every tier in this role tab to Auto (0) through the existing
  // per-tier PUT, reporting partial failures instead of hiding them.
  const handleResetAllToAuto = async () => {
    setResetAutoOpen(false);
    let failed = 0;
    for (const tier of tiers) {
      const existing = tier.role_settings ?? [];
      const roleSettings = (tier.roles ?? []).map((role, index) => {
        const setting = existing.find((entry) => entry.role === role);
        return {
          role,
          auto_pick: setting?.auto_pick ?? tier.auto_pick ?? true,
          idx: setting?.idx ?? index,
          min_difficulty: 0,
        };
      });
      if (roleSettings.length === 0) continue;
      try {
        await updateTier.mutateAsync({
          tierId: tier.id,
          role_settings: roleSettings,
        });
      } catch {
        failed += 1;
      }
    }
    if (failed > 0) {
      toast.error(
        t(($) => $.settings.tiers.reset_all_auto_partial_toast, {
          failed,
          total: tiers.length,
        }),
      );
    } else {
      toast.success(t(($) => $.settings.tiers.reset_all_auto_done_toast));
    }
  };

  // The arrows reorder inside the active tab only, so a tier's position in
  // another role is untouched.
  const handleMove = async (tier: ModelTier, direction: -1 | 1) => {
    const ids = tiers.map((row) => row.id);
    const from = ids.indexOf(tier.id);
    const to = from + direction;
    if (from < 0 || to < 0 || to >= ids.length) return;
    const next = [...ids];
    next.splice(from, 1);
    next.splice(to, 0, tier.id);
    try {
      await reorderTiers.mutateAsync({ ids: next, role: activeRole });
    } catch {
      toast.error(t(($) => $.settings.tiers.reorder_failed_toast));
    }
  };

  return (
    <SettingsTab
      title={t(($) => $.settings.tiers.title)}
      description={t(($) => $.settings.tiers.description)}
      scope="workspace"
    >
      <SettingsSection title={t(($) => $.settings.tiers.list_title)}>
        <SettingsCard>
          {!canManage && <SettingsReadOnlyNotice wsId={wsId} />}
          <Tabs
            value={activeRole}
            onValueChange={(value) => setSelectedRole(String(value))}
            className="gap-0"
          >
            <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2">
              <TabsList
                aria-label={t(($) => $.settings.tiers.role_tabs_label)}
                data-testid="tier-role-tabs"
              >
                {roles.map((entry) => (
                  <TabsTrigger
                    key={entry}
                    value={entry}
                    data-testid={`tier-role-tab-${entry}`}
                  >
                    {roleLabel(entry)}
                  </TabsTrigger>
                ))}
              </TabsList>
              {canManage && (
                <div className="flex items-center gap-2">
                  <Button
                    variant="outline"
                    data-testid="tier-reset-all-auto"
                    disabled={tiers.length === 0 || updateTier.isPending}
                    onClick={() => setResetAutoOpen(true)}
                  >
                    {t(($) => $.settings.tiers.reset_all_auto_action)}
                  </Button>
                  <Button
                    variant="outline"
                    data-testid="tier-manage-roles"
                    onClick={() => setRolesOpen(true)}
                  >
                    {t(($) => $.settings.tiers.manage_roles)}
                  </Button>
                  <Button onClick={() => openEditor(null)}>
                    {t(($) => $.settings.tiers.add_tier)}
                  </Button>
                </div>
              )}
            </div>
            <TabsContent value={activeRole} className="min-h-0">
              {tiersQuery.isLoading ? (
                <p className="px-4 py-6 text-body text-muted-foreground">
                  {t(($) => $.settings.tiers.loading)}
                </p>
              ) : tiers.length === 0 ? (
                <div className="space-y-2 px-4 py-6">
                  <p className="font-medium">
                    {t(($) => $.settings.tiers.empty_role_title, {
                      role: roleLabel(activeRole),
                    })}
                  </p>
                  <p className="text-body text-muted-foreground">
                    {t(($) => $.settings.tiers.empty_description)}
                  </p>
                </div>
              ) : (
                <ul className="divide-y">
                  {tiers.map((tier, index) => {
                    const state = membersByTier.get(tier.id);
                    return (
                      <TierRow
                        key={tier.id}
                        tier={tier}
                        role={activeRole}
                        members={state?.members ?? []}
                        membersLoading={state?.loading ?? false}
                        position={index}
                        total={tiers.length}
                        canManage={canManage}
                        onEdit={() => openEditor(tier)}
                        onDelete={() => setDeletingTier(tier)}
                        onClearCooldown={() => handleClearCooldown(tier)}
                        onApplySuggestion={() => void handleApplySuggestion(tier)}
                        onMove={(direction) => void handleMove(tier, direction)}
                        movePending={reorderTiers.isPending}
                        clearPending={clearCooldown.isPending}
                        applyPending={updateTier.isPending}
                      />
                    );
                  })}
                </ul>
              )}
            </TabsContent>
          </Tabs>
        </SettingsCard>
      </SettingsSection>

      {rolesOpen && (
        <TierRolesDialog
          wsId={wsId}
          roles={rolesQuery.data ?? []}
          roleLabel={roleLabel}
          onClose={() => setRolesOpen(false)}
        />
      )}

      {editorOpen && (
        <TierEditorDialog
          wsId={wsId}
          tier={editingTier}
          defaultRole={editorRole}
          roleOptions={roles}
          roleLabel={roleLabel}
          onClose={() => {
            setEditorOpen(false);
            setEditingTier(null);
          }}
          onSaved={() => {
            setEditorOpen(false);
            setEditingTier(null);
          }}
          createTier={createTier}
          updateTier={updateTier}
          createMember={createMember}
          updateMember={updateMember}
          deleteMember={deleteMember}
        />
      )}

      <AlertDialog
        open={resetAutoOpen}
        onOpenChange={(open) => setResetAutoOpen(open)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t(($) => $.settings.tiers.reset_all_auto_title)}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t(($) => $.settings.tiers.reset_all_auto_description)}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>
              {t(($) => $.settings.tiers.cancel)}
            </AlertDialogCancel>
            <AlertDialogAction
              data-testid="tier-reset-all-auto-confirm"
              onClick={() => void handleResetAllToAuto()}
            >
              {t(($) => $.settings.tiers.reset_all_auto_confirm)}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog
        open={deletingTier !== null}
        onOpenChange={(open) => {
          if (!open) setDeletingTier(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t(($) => $.settings.tiers.delete_title)}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {deletingTier
                ? t(($) => $.settings.tiers.delete_description, {
                    name: deletingTier.name,
                  })
                : null}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t(($) => $.settings.tiers.cancel)}</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => {
                if (!deletingTier) return;
                deleteTier.mutate(deletingTier.id, {
                  onSuccess: () => {
                    toast.success(t(($) => $.settings.tiers.removed_toast));
                    setDeletingTier(null);
                  },
                  onError: () => {
                    toast.error(t(($) => $.settings.tiers.remove_failed_toast));
                  },
                });
              }}
            >
              {t(($) => $.settings.tiers.delete_confirm)}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      <InheritanceTab />
    </SettingsTab>
  );
}
/** Dialog contract: named so consumers don't couple to the hook shape. */
export interface TierCreateMutation {
  mutateAsync: (input: ModelTierInput) => Promise<ModelTier>;
  isPending: boolean;
}
export interface TierUpdateMutation {
  mutateAsync: (input: ModelTierInput & { tierId: string }) => Promise<ModelTier>;
  isPending: boolean;
}
export interface TierMemberMutation {
  mutateAsync: (
    input: ModelTierMemberInput & { tierId: string },
  ) => Promise<ModelTierMember>;
  isPending: boolean;
}
export interface TierMemberUpdateMutation {
  mutateAsync: (
    input: ModelTierMemberInput & { tierId: string; memberId: string },
  ) => Promise<ModelTierMember>;
  isPending: boolean;
}
export interface TierMemberDeleteMutation {
  mutateAsync: (input: { tierId: string; memberId: string }) => Promise<void>;
  isPending: boolean;
}

/** One editable member line. `id` is absent until the row is saved. */
interface DraftMember {
  key: string;
  id?: string;
  provider: string;
  model: string;
  thinkingLevel: string;
  runtimeId: string;
  requiresRuntime: boolean;
  providerSlots: string;
  resumeConcurrency: string;
  enabled: boolean;
}

let draftSeq = 0;
function nextDraftKey(): string {
  draftSeq += 1;
  return `draft-${draftSeq}`;
}

function draftFromMember(member: ModelTierMember): DraftMember {
  return {
    key: nextDraftKey(),
    id: member.id,
    provider: member.provider,
    model: member.model,
    thinkingLevel: member.thinking_level ?? "",
    runtimeId: member.runtime_id ?? "",
    requiresRuntime: false,
    providerSlots: String(member.provider_slots),
    resumeConcurrency: String(member.resume_concurrency ?? 0),
    enabled: member.enabled,
  };
}

function blankDraftMember(): DraftMember {
  return {
    key: nextDraftKey(),
    provider: "",
    model: "",
    thinkingLevel: "",
    runtimeId: "",
    requiresRuntime: true,
    // A free provider usually runs one session at a time; the admin can raise
    // it per member (M-481 keeps slots on the member).
    providerSlots: "1",
    resumeConcurrency: "0",
    enabled: true,
  };
}

/**
 * Create/edit dialog (M-481). Large and scrollable: a profile block on top and
 * the ordered member editor below. Members are reconciled on save — deletes,
 * then per-row writes, then a two-phase position pass — because the API has no
 * atomic "replace members" call and the (tier_id, position) unique index
 * rejects a straight swap.
 */
function TierEditorDialog({
  wsId,
  tier,
  defaultRole,
  roleOptions,
  roleLabel,
  onClose,
  onSaved,
  createTier,
  updateTier,
  createMember,
  updateMember,
  deleteMember,
}: {
  wsId: string;
  tier: MmxModelTier | null;
  /** The tab "Add tier" was pressed on; a new tier starts in that role. */
  defaultRole: string;
  /** The workspace registry, so a custom role is assignable too (M-498). */
  roleOptions: string[];
  roleLabel: (key: string) => string;
  onClose: () => void;
  onSaved: () => void;
  createTier: TierCreateMutation;
  updateTier: TierUpdateMutation;
  createMember: TierMemberMutation;
  updateMember: TierMemberUpdateMutation;
  deleteMember: TierMemberDeleteMutation;
}) {
  const { t } = useT("moct");
  const [name, setName] = useState(tier?.name ?? "");
  const [cost, setCost] = useState(tier?.cost ?? "");
  const [quality, setQuality] = useState(
    tier?.quality !== undefined ? String(tier.quality) : "",
  );
  // M-446: explicit clear-to-unknown. Blank-on-edit is NOT a clear (it keeps
  // the value, same as the API's omitted semantics) — the admin must check
  // this to send quality: null. Only meaningful when editing a measured value.
  const [clearQuality, setClearQuality] = useState(false);
  const [serviceTier, setServiceTier] = useState(tier?.service_tier ?? "");
  const [enabled, setEnabled] = useState(tier?.enabled ?? true);
  const [roles, setRoles] = useState<string[]>(
    tier?.roles ?? (defaultRole ? [defaultRole] : []),
  );
  const [roleAutoPick, setRoleAutoPick] = useState<Record<string, boolean>>(
    () => Object.fromEntries(
      (tier?.roles ?? (defaultRole ? [defaultRole] : [])).map((role) => [
        role,
        tier?.role_settings?.find((setting) => setting.role === role)?.auto_pick ??
          tier?.auto_pick ??
          !(tier?.manual_only ?? false),
      ]),
    ),
  );
  const rolePositions = Object.fromEntries(
    (tier?.role_settings ?? []).map((setting) => [setting.role, setting.idx]),
  );
  // M-888/M-1330: per-role min_difficulty. 0 = Auto (derived from quality and
  // cost band); 1..5 is an explicit manual floor.
  const [roleMinDifficulty, setRoleMinDifficulty] = useState<Record<string, number>>(
    () => Object.fromEntries(
      (tier?.roles ?? (defaultRole ? [defaultRole] : [])).map((role) => [
        role,
        tier?.role_settings?.find((setting) => setting.role === role)?.min_difficulty ?? 0,
      ]),
    ),
  );
  const nextRolePosition = Math.max(-1, ...Object.values(rolePositions)) + 1;
  const positionForRole = (role: string) => {
    if (rolePositions[role] !== undefined) return rolePositions[role]!;
    const before = roles.slice(0, roles.indexOf(role));
    return nextRolePosition + before.filter((item) => rolePositions[item] === undefined).length;
  };
  const [quotaKinds, setQuotaKinds] = useState<string[]>(
    tier?.quota_kinds ?? [],
  );
  const [ctxMax, setCtxMax] = useState(
    String(tier?.ctx_max_tokens ?? 280000),
  );
  const [compactPct, setCompactPct] = useState(
    String(tier?.compact_at_pct ?? 75),
  );
  // M-1008: explicit session resume ceiling; empty = unset (clears on save).
  const [ceiling, setCeiling] = useState(
    tier?.context_ceiling_tokens != null ? String(tier.context_ceiling_tokens) : "",
  );
  // M-800: raw text for the tier custom_args editor. Space-separated; the
  // agreed codemode args are `--agent codemode-dev`. Always sent on save so
  // clearing the field rolls back to the default launch (custom_args = []).
  const [customArgsText, setCustomArgsText] = useState(
    (tier?.custom_args ?? []).join(" "),
  );
  // M-959: session cost regime + per-regime parameters, seeded from the
  // tier's cost_config. Blank fields omit the key (server defaults apply).
  const cfgText = (key: string, fallback = "") => {
    const v = tier?.cost_config?.[key];
    return v === undefined ? fallback : String(v);
  };
  const [costModel, setCostModel] = useState(
    tier?.cost_model ?? "token_quota",
  );
  const [costInputPer1m, setCostInputPer1m] = useState(() => cfgText("input_per_1m_usd"));
  const [costOutputPer1m, setCostOutputPer1m] = useState(() => cfgText("output_per_1m_usd"));
  const [costCacheReadPer1m, setCostCacheReadPer1m] = useState(() => cfgText("cache_read_per_1m_usd"));
  const [costCacheWritePer1m, setCostCacheWritePer1m] = useState(() => cfgText("cache_write_per_1m_usd"));
  const [costWarmDiscount, setCostWarmDiscount] = useState(() => cfgText("warm_cache_discount", "0.75"));
  const [costWindowMinutes, setCostWindowMinutes] = useState(() => cfgText("session_window_minutes", "60"));
  const [costCreditUsd, setCostCreditUsd] = useState(() => cfgText("credit_cost_usd"));
  const [costMinRemaining, setCostMinRemaining] = useState(() => cfgText("min_remaining_minutes", "5"));
  const [costPowerWatts, setCostPowerWatts] = useState(() => cfgText("power_watts", "300"));
  const [costKwhRate, setCostKwhRate] = useState(() => cfgText("kwh_rate_usd", "0.15"));
  const [rows, setRows] = useState<DraftMember[] | null>(
    tier ? null : [blankDraftMember()],
  );
  const [error, setError] = useState("");
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});

  // Existing members land after the dialog opens; seed the editable rows once.
  const membersQuery = useQuery(modelTierMembersOptions(wsId, tier?.id ?? ""));
  const workspaceMembersQuery = useQuery(memberListOptions(wsId));
  const workspaceMembers = workspaceMembersQuery.data ?? [];
  const currentMember = useCurrentMember(wsId);
  useEffect(() => {
    if (rows !== null || !tier) return;
    if (!membersQuery.isSuccess) return;
    setRows(membersQuery.data.map(draftFromMember));
  }, [rows, tier, membersQuery.isSuccess, membersQuery.data]);

  const runtimesQuery = useQuery(runtimeListOptions(wsId));
  const runtimes = useMemo(
    () => runtimesQuery.data ?? [],
    [runtimesQuery.data],
  );

  const pending =
    createTier.isPending ||
    updateTier.isPending ||
    createMember.isPending ||
    updateMember.isPending ||
    deleteMember.isPending;

  const ctxTokens = Number(ctxMax);
  const compactTokens =
    Number.isFinite(ctxTokens) && Number.isFinite(Number(compactPct))
      ? Math.round((ctxTokens * Number(compactPct)) / 100)
      : 0;

  const updateRow = (key: string, patch: Partial<DraftMember>) => {
    setRows((prev) =>
      (prev ?? []).map((row) => (row.key === key ? { ...row, ...patch } : row)),
    );
  };

  const moveRow = (index: number, direction: -1 | 1) => {
    setRows((prev) => {
      if (!prev) return prev;
      const to = index + direction;
      if (to < 0 || to >= prev.length) return prev;
      const next = [...prev];
      const [row] = next.splice(index, 1);
      if (row) next.splice(to, 0, row);
      return next;
    });
  };

  /**
   * Persists the draft rows against a saved tier. `baseIndex` is the first
   * position these rows own: 0 when editing, 1 when creating (the server
   * backfilled member 0 from the profile's first runtime/model).
   */
  const reconcileMembers = async (
    tierId: string,
    draft: DraftMember[],
    existing: ModelTierMember[],
    baseIndex = 0,
  ) => {
    const keptIds = new Set(draft.map((row) => row.id).filter(Boolean));
    for (const member of existing) {
      if (!keptIds.has(member.id)) {
        await deleteMember.mutateAsync({ tierId, memberId: member.id });
      }
    }

    // Park new rows above every stored position: their final slot may still be
    // occupied while the swap is in progress. With no stored members every
    // target slot is free, so the rows can be written in final order at once.
    const slotsFree = existing.length === 0;
    const scratch =
      Math.max(0, ...existing.map((member) => member.position)) +
      POSITION_SCRATCH_GAP;
    const positions = new Map<string, number>();
    for (const member of existing) positions.set(member.id, member.position);
    const createdIds = new Map<string, string>();

    for (const [index, row] of draft.entries()) {
      const fields: ModelTierMemberInput = {
        provider: providerForMember({
          runtimeId: row.runtimeId,
          legacyProvider: row.provider,
          runtimes,
        }),
        model: row.model.trim(),
        thinking_level: row.thinkingLevel.trim(),
        runtime_id: row.runtimeId,
        // M-959: hour_quota clamps to the single paid session.
        provider_slots: costModel === "hour_quota" ? 1 : Number(row.providerSlots),
        resume_concurrency: costModel === "hour_quota" ? 0 : Number(row.resumeConcurrency),
      };
      if (row.id) {
        await updateMember.mutateAsync({
          tierId,
          memberId: row.id,
          ...fields,
        });
      } else {
        const position = slotsFree ? baseIndex + index : scratch + index;
        const created = await createMember.mutateAsync({
          tierId,
          position,
          ...fields,
        });
        createdIds.set(row.key, created.id);
        positions.set(created.id, position);
      }
    }

    // Final order is the row order. Resolve every row's id first, then move
    // the rows whose position is wrong: park them, then place them.
    const ordered = draft.map((row, index) => ({
      id: row.id ?? createdIds.get(row.key) ?? "",
      target: baseIndex + index,
    }));
    const moving = ordered.filter(
      (entry) => entry.id !== "" && positions.get(entry.id) !== entry.target,
    );
    if (moving.length === 0) return;
    const parkingBase =
      Math.max(0, ...Array.from(positions.values())) + POSITION_SCRATCH_GAP;
    for (const [index, entry] of moving.entries()) {
      await updateMember.mutateAsync({
        tierId,
        memberId: entry.id,
        position: parkingBase + index,
      });
    }
    for (const entry of moving) {
      await updateMember.mutateAsync({
        tierId,
        memberId: entry.id,
        position: entry.target,
      });
    }
  };

  const handleSave = async () => {
    setError("");
    if (rows === null) return;
    const nextErrors: Record<string, string> = {};
    if (!/^[a-z0-9][a-z0-9._|()[\]-]*$/.test(name.trim()) || name.trim().length > 40)
      nextErrors.name = t(($) => $.settings.tiers.name_required);
    if (!clearQuality && quality.trim() !== "") {
      const q = Number(quality);
      if (!Number.isInteger(q) || q < 0 || q > 100)
        nextErrors.quality = t(($) => $.settings.tiers.quality_invalid);
    }
    if (cost.trim() !== "" && !Number.isFinite(Number(cost)))
      nextErrors.cost = t(($) => $.settings.tiers.cost_invalid);
    // M-959: every filled cost-parameter must be a non-negative number;
    // the warm discount is a fraction.
    const costParams: Array<[string, string]> =
      costModel === "hour_quota"
        ? [["credit", costCreditUsd], ["window", costWindowMinutes], ["remaining", costMinRemaining]]
        : costModel === "local_power"
          ? [["watts", costPowerWatts], ["rate", costKwhRate]]
          : [["input", costInputPer1m], ["output", costOutputPer1m], ["cache-read", costCacheReadPer1m], ["cache-write", costCacheWritePer1m], ["warm", costWarmDiscount]];
    for (const [key, value] of costParams) {
      if (value.trim() === "") continue;
      const n = Number(value);
      if (!Number.isFinite(n) || n < 0 || (key === "warm" && n > 1))
        nextErrors["cost-" + key] = t(($) => $.settings.tiers.cost_invalid);
    }
    const ctx = Number(ctxMax);
    if (!Number.isInteger(ctx) || ctx < 1024 || ctx > 2000000)
      nextErrors.ctx = t(($) => $.settings.tiers.ctx_invalid);
    const pct = Number(compactPct);
    if (!Number.isInteger(pct) || pct < 1 || pct > 100)
      nextErrors.compact = t(($) => $.settings.tiers.compact_invalid);
    const ceilingValue = ceiling.trim() === "" ? null : Number(ceiling);
    if (
      ceilingValue !== null &&
      (!Number.isInteger(ceilingValue) || ceilingValue < 1024 || ceilingValue > 10000000)
    )
      nextErrors.ceiling = t(($) => $.settings.tiers.ceiling_invalid);
    if (rows.length === 0) nextErrors.members = t(($) => $.settings.tiers.members_empty);
    rows.forEach((row, index) => {
      const selectedProvider = runtimes.find(
        (runtime) => runtime.id === row.runtimeId,
      )?.provider;
      if (
        (!selectedProvider && !row.provider.trim()) ||
        !row.model.trim() ||
        (!row.runtimeId && row.requiresRuntime)
      )
        nextErrors[`member-${row.key}`] = t(($) => $.settings.tiers.member_required);
      const rowSlots = Number(row.providerSlots);
      if (!Number.isInteger(rowSlots) || rowSlots < 1)
        nextErrors[`member-slots-${row.key}`] = t(
          ($) => $.settings.tiers.member_invalid_slots,
        );
      const rowResume = Number(row.resumeConcurrency);
      if (!Number.isInteger(rowResume) || rowResume < 0)
        nextErrors[`member-resume-${row.key}`] = t(
          ($) => $.settings.tiers.member_invalid_resume,
        );
      void index;
    });
    setFieldErrors(nextErrors);
    if (Object.keys(nextErrors).length > 0) return;

    // M-800: space-separated CLI args appended after the agent's own
    // custom_args at claim time (antigravity only). M-826: omit the field
    // for other providers so a save never trips the server's provider
    // check — except when the field or the stored value is non-empty, so
    // typed args surface the server's error and a legacy value can clear.
    const customArgs = customArgsText
      .split(/\s+/)
      .map((arg) => arg.trim())
      .filter(Boolean);
    const firstRow = rows[0];
    const dialogProvider =
      tier?.provider ??
      (firstRow
        ? providerForMember({
            runtimeId: firstRow.runtimeId,
            legacyProvider: firstRow.provider,
            runtimes,
          })
        : "");
    const sendCustomArgs =
      dialogProvider === "antigravity" ||
      customArgs.length > 0 ||
      (tier?.custom_args?.length ?? 0) > 0;
    const profile: ModelTierInput = {
      name: name.trim(),
      ...(serviceTier.trim() ? { service_tier: serviceTier.trim() } : {}),
      ...(cost.trim() !== "" ? { cost: cost.trim() } : {}),
      // M-446: checked clear sends an explicit null (unknown). Unchecked blank
      // omits (keeps the stored value); only the checkbox clears.
      ...(clearQuality && tier
        ? { quality: null }
        : quality.trim() !== ""
          ? { quality: Number(quality) }
          : {}),
      enabled,
      roles,
      role_settings: roles.map((role) => ({
        role,
        auto_pick: roleAutoPick[role] ?? tier?.auto_pick ?? true,
        idx: positionForRole(role),
        min_difficulty: roleMinDifficulty[role] ?? 0,
      })),
      // Compatibility for older servers and clients: aggregate enabled roles.
      auto_pick: roles.some((role) => roleAutoPick[role] ?? tier?.auto_pick ?? true),
      // M-497: is_free is no longer an input — the server derives it from
      // quota_kinds, so the dialog has no Free tier switch.
      quota_kinds: quotaKinds,
      // M-959: persist the chosen regime with only its own parameters.
      cost_model: costModel,
      cost_config: (() => {
        const num = (s: string) =>
          s.trim() === "" ? undefined : Number(s);
        const put = (obj: Record<string, number>, key: string, value: string) => {
          const n = num(value);
          if (n !== undefined) obj[key] = n;
        };
        const cfg: Record<string, number> = {};
        if (costModel === "hour_quota") {
          put(cfg, "session_window_minutes", costWindowMinutes);
          put(cfg, "credit_cost_usd", costCreditUsd);
          put(cfg, "min_remaining_minutes", costMinRemaining);
        } else if (costModel === "local_power") {
          put(cfg, "power_watts", costPowerWatts);
          put(cfg, "kwh_rate_usd", costKwhRate);
        } else {
          put(cfg, "input_per_1m_usd", costInputPer1m);
          put(cfg, "output_per_1m_usd", costOutputPer1m);
          put(cfg, "cache_read_per_1m_usd", costCacheReadPer1m);
          put(cfg, "cache_write_per_1m_usd", costCacheWritePer1m);
          put(cfg, "warm_cache_discount", costWarmDiscount);
        }
        return cfg;
      })(),
      ctx_max_tokens: ctx,
      compact_at_pct: pct,
      context_ceiling_tokens: ceilingValue,
      ...(sendCustomArgs ? { custom_args: customArgs } : {}),
    };

    try {
      if (tier) {
        await updateTier.mutateAsync({ tierId: tier.id, ...profile });
        await reconcileMembers(tier.id, rows, membersQuery.data ?? []);
        toast.success(t(($) => $.settings.tiers.updated_toast));
      } else {
        // The create endpoint still needs the profile's first model, and the
        // server backfills member 0 from it; the rest are added below.
        const first = rows[0]!;
        const created = await createTier.mutateAsync({
          ...profile,
          provider: providerForMember({
            runtimeId: first.runtimeId,
            legacyProvider: first.provider,
            runtimes,
          }),
          model: first.model.trim(),
          runtime_id: first.runtimeId,
          ...(first.thinkingLevel.trim()
            ? { thinking_level: first.thinkingLevel.trim() }
            : {}),
          provider_slots: costModel === "hour_quota" ? 1 : Number(first.providerSlots),
        });
        await reconcileMembers(created.id, rows.slice(1), [], 1);
        toast.success(t(($) => $.settings.tiers.added_toast));
      }
      onSaved();
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        setFieldErrors((prev) => ({
          ...prev,
          name: t(($) => $.settings.tiers.name_taken),
        }));
        return;
      }
      // M-826: surface the server's 4xx message (e.g. an antigravity-only
      // custom_args rejection) instead of always showing the generic toast.
      setError(clientErrorMessage(e) ?? t(($) => $.settings.tiers.save_failed_toast));
    }
  };

  const quotaOptions = [
    { kind: "free_daily", label: t(($) => $.settings.tiers.quota_free_daily) },
    { kind: "free", label: t(($) => $.settings.tiers.quota_free) },
    { kind: "local", label: t(($) => $.settings.tiers.quota_local) },
    { kind: "quota_5_hours", label: t(($) => $.settings.tiers.quota_5_hours) },
    { kind: "quota_daily", label: t(($) => $.settings.tiers.quota_daily) },
    { kind: "quota_weekly", label: t(($) => $.settings.tiers.quota_weekly) },
    { kind: "quota_monthly", label: t(($) => $.settings.tiers.quota_monthly) },
  ];
  const quotaLabel = (kind: string) =>
    quotaOptions.find((entry) => entry.kind === kind)?.label ?? kind;
  // Selection order is kept: a newly ticked kind joins the end of the tags.
  const toggleQuota = (kind: string, checked: boolean) =>
    setQuotaKinds((prev) =>
      checked
        ? [...prev.filter((k) => k !== kind), kind]
        : prev.filter((k) => k !== kind),
    );

  // M-959: one labelled numeric field for the cost-model section.
  const costField = (
    id: string,
    label: string,
    value: string,
    setter: (v: string) => void,
    placeholder: string,
  ) => (
    <div className="space-y-1.5" key={id}>
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        data-testid={id}
        inputMode="decimal"
        value={value}
        onChange={(e) => setter(e.target.value)}
        placeholder={placeholder}
      />
    </div>
  );

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent
        data-testid="tier-editor"
        className="grid max-h-[calc(100%-2rem)] grid-rows-[auto_minmax(0,1fr)_auto] overflow-hidden sm:max-w-[960px]"
      >
        <DialogHeader>
          <DialogTitle>
            {tier
              ? t(($) => $.settings.tiers.edit_title)
              : t(($) => $.settings.tiers.add_title)}
          </DialogTitle>
        </DialogHeader>
        <div
          data-testid="tier-editor-body"
          className="-mx-1 min-h-0 space-y-5 overflow-y-auto px-1 pb-1"
        >
          <p className="text-caption text-muted-foreground">
            {t(($) => $.settings.tiers.editor_description)}
          </p>

          {/* M-498: Enabled sits at the top next to the name. Everything else
              is inside the fieldset below, which the browser disables and the
              class grays out while the tier is off; Enabled, Cancel and Save
              stay live. */}
          <div className="grid grid-cols-2 items-start gap-4 md:grid-cols-4">
            <div className="col-span-2 space-y-1.5 md:col-span-3">
              <Label htmlFor="tier-name">{t(($) => $.settings.tiers.name_label)}</Label>
              <Input
                id="tier-name"
                value={name}
                disabled={!enabled}
                onChange={(e) => setName(e.target.value)}
                placeholder={t(($) => $.settings.tiers.name_placeholder)}
              />
              {fieldErrors.name && (
                <p className="text-caption text-destructive">
                  {fieldErrors.name}
                </p>
              )}
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="tier-enabled">
                {t(($) => $.settings.tiers.enabled_label)}
              </Label>
              <div className="flex h-9 items-center">
                <Switch
                  id="tier-enabled"
                  data-testid="tier-enabled-switch"
                  checked={enabled}
                  onCheckedChange={setEnabled}
                />
              </div>
              <p className="text-caption text-muted-foreground">
                {t(($) => $.settings.tiers.enabled_hint)}
              </p>
            </div>
          </div>

          <fieldset
            disabled={!enabled}
            data-testid="tier-editor-fields"
            className={cn("space-y-5", !enabled && "opacity-60")}
          >
          <div className="grid gap-4 md:grid-cols-3">
            <div className="space-y-1.5">
              <Label htmlFor="tier-cost">{t(($) => $.settings.tiers.cost_label)}</Label>
              <Input
                id="tier-cost"
                inputMode="decimal"
                value={cost}
                onChange={(e) => setCost(e.target.value)}
                placeholder={t(($) => $.settings.tiers.optional_placeholder)}
              />
              {fieldErrors.cost && (
                <p className="text-caption text-destructive">
                  {fieldErrors.cost}
                </p>
              )}
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="tier-quality">
                {t(($) => $.settings.tiers.quality_label)}
              </Label>
              <Input
                id="tier-quality"
                inputMode="numeric"
                value={clearQuality ? "" : quality}
                onChange={(e) => setQuality(e.target.value)}
                placeholder="0–100"
                disabled={clearQuality}
              />
              {tier && typeof tier.quality === "number" && (
                <label
                  htmlFor="tier-quality-clear"
                  className="flex items-center gap-2 text-caption text-muted-foreground"
                >
                  <Checkbox
                    id="tier-quality-clear"
                    checked={clearQuality}
                    onCheckedChange={(v) => setClearQuality(v === true)}
                  />
                  {t(($) => $.settings.tiers.quality_clear)}
                </label>
              )}
              {fieldErrors.quality && (
                <p className="text-caption text-destructive">
                  {fieldErrors.quality}
                </p>
              )}
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="tier-service">
                {t(($) => $.settings.tiers.service_label)}
              </Label>
              <Input
                id="tier-service"
                value={serviceTier}
                onChange={(e) => setServiceTier(e.target.value)}
                placeholder={t(($) => $.settings.tiers.optional_placeholder)}
              />
            </div>
          </div>

          {/* M-959: session cost model — token, 1h-lease, or local power. */}
          <div className="space-y-3" data-testid="tier-cost-model">
            <div className="space-y-1.5">
              <Label htmlFor="tier-cost-model-select">
                {t(($) => $.settings.tiers.cost_model_label)}
              </Label>
              <select
                id="tier-cost-model-select"
                data-testid="tier-cost-model-select"
                className="h-8 rounded-md border bg-background px-2 text-body"
                value={costModel}
                onChange={(event) => setCostModel(event.target.value)}
              >
                <option value="token_quota">{t(($) => $.settings.tiers.cost_model_token)}</option>
                <option value="hour_quota">{t(($) => $.settings.tiers.cost_model_hour)}</option>
                <option value="local_power">{t(($) => $.settings.tiers.cost_model_local)}</option>
              </select>
            </div>
            {costModel === "token_quota" && (
              <div className="grid gap-4 md:grid-cols-3">
                {costField("tier-cost-input", t(($) => $.settings.tiers.cost_input_per_1m), costInputPer1m, setCostInputPer1m, "3")}
                {costField("tier-cost-output", t(($) => $.settings.tiers.cost_output_per_1m), costOutputPer1m, setCostOutputPer1m, "15")}
                {costField("tier-cost-cache-read", t(($) => $.settings.tiers.cost_cache_read_per_1m), costCacheReadPer1m, setCostCacheReadPer1m, "0.30")}
                {costField("tier-cost-cache-write", t(($) => $.settings.tiers.cost_cache_write_per_1m), costCacheWritePer1m, setCostCacheWritePer1m, "3.75")}
                {costField("tier-cost-warm-discount", t(($) => $.settings.tiers.cost_warm_discount), costWarmDiscount, setCostWarmDiscount, "0.75")}
              </div>
            )}
            {costModel === "hour_quota" && (
              <div className="space-y-3">
                <div className="grid gap-4 md:grid-cols-3">
                  {costField("tier-cost-window", t(($) => $.settings.tiers.cost_window_minutes), costWindowMinutes, setCostWindowMinutes, "60")}
                  {costField("tier-cost-credit", t(($) => $.settings.tiers.cost_credit_usd), costCreditUsd, setCostCreditUsd, "1.50")}
                  {costField("tier-cost-min-remaining", t(($) => $.settings.tiers.cost_min_remaining), costMinRemaining, setCostMinRemaining, "5")}
                </div>
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.settings.tiers.cost_model_hour_hint)}
                </p>
              </div>
            )}
            {costModel === "local_power" && (
              <div className="grid gap-4 md:grid-cols-2">
                {costField("tier-cost-watts", t(($) => $.settings.tiers.cost_power_watts), costPowerWatts, setCostPowerWatts, "300")}
                {costField("tier-cost-kwh", t(($) => $.settings.tiers.cost_kwh_rate), costKwhRate, setCostKwhRate, "0.15")}
              </div>
            )}
          </div>

          <div className="space-y-4">
            {/* M-543: the same tag multi-select the quota kinds use. Roles
                come from the workspace registry, so a custom role is
                assignable without a code change. */}
            <div className="space-y-1.5" data-testid="tier-roles-select">
              <Label>{t(($) => $.settings.tiers.roles_label)}</Label>
              <div className="flex flex-wrap items-center gap-1.5">
                {roles.length === 0 ? (
                  <span
                    data-testid="tier-roles-none"
                    className="text-body text-muted-foreground"
                  >
                    {t(($) => $.settings.tiers.roles_none)}
                  </span>
                ) : (
                  roles.map((entry) => (
                    <Badge
                      key={entry}
                      variant="secondary"
                      data-testid={`tier-role-tag-${entry}`}
                      className="gap-1 pr-1"
                    >
                      {roleLabel(entry)}
                      <button
                        type="button"
                        aria-label={t(($) => $.settings.tiers.role_tag_remove, {
                          name: roleLabel(entry),
                        })}
                        className="rounded-sm p-0.5 hover:bg-surface-hover"
                        onClick={() =>
                          setRoles((prev) => prev.filter((r) => r !== entry))
                        }
                      >
                        <X aria-hidden="true" className="size-3" />
                      </button>
                    </Badge>
                  ))
                )}
                <Popover>
                  <PopoverTrigger
                    render={
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        data-testid="tier-roles-add"
                        aria-label={t(($) => $.settings.tiers.roles_select)}
                      >
                        <Plus aria-hidden="true" className="size-3.5" />
                        {t(($) => $.settings.tiers.roles_add)}
                      </Button>
                    }
                  />
                  <PopoverContent align="start" className="w-60 p-1">
                    {roleOptions.length === 0 ? (
                      <p className="px-2 py-1.5 text-caption text-muted-foreground">
                        {t(($) => $.settings.tiers.roles_empty)}
                      </p>
                    ) : (
                      roleOptions.map((entry) => (
                        <label
                          key={entry}
                          htmlFor={`tier-role-${entry}`}
                          className="flex items-center gap-2 rounded-sm px-2 py-1.5 text-body hover:bg-surface-hover"
                        >
                          <Checkbox
                            id={`tier-role-${entry}`}
                            checked={roles.includes(entry)}
                            onCheckedChange={(checked) => {
                              if (checked === true) {
                                setRoles((prev) => [...prev.filter((r) => r !== entry), entry]);
                                setRoleAutoPick((prev) => ({
                                  ...prev,
                                  [entry]: tier?.auto_pick ?? true,
                                }));
                                setRoleMinDifficulty((prev) => ({
                                  ...prev,
                                  [entry]:
                                    tier?.role_settings?.find((setting) => setting.role === entry)
                                      ?.min_difficulty ?? 0,
                                }));
                              } else {
                                setRoles((prev) => prev.filter((r) => r !== entry));
                                setRoleAutoPick((prev) => {
                                  const next = { ...prev };
                                  delete next[entry];
                                  return next;
                                });
                              }
                            }}
                          />
                          {roleLabel(entry)}
                        </label>
                      ))
                    )}
                  </PopoverContent>
                </Popover>
              </div>
              <p className="text-caption text-muted-foreground">
                {t(($) => $.settings.tiers.roles_hint)}
              </p>
            </div>
            <div className="space-y-1.5" data-testid="tier-role-auto-pick-rows">
              <Label>{t(($) => $.settings.tiers.auto_pick_label)}</Label>
              {roles.length === 0 ? (
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.settings.tiers.roles_none)}
                </p>
              ) : (
                <div className="space-y-1">
                  {roles.map((role) => {
                    const autoPick = roleAutoPick[role] ?? tier?.auto_pick ?? true;
                    const settingId = `tier-role-auto-pick-${role}`;
                    return (
                      <div
                        key={role}
                        data-testid={`tier-role-setting-${role}`}
                        className="flex items-center gap-2 rounded-md border px-2 py-1.5"
                      >
                        <Label
                          id={`${settingId}-label`}
                          htmlFor={settingId}
                          className="min-w-0 flex-1 truncate"
                        >
                          {roleLabel(role)}
                        </Label>
                        <span className="text-caption text-muted-foreground">
                          #{positionForRole(role)}
                        </span>
                        <Switch
                          id={settingId}
                          data-testid={`tier-role-auto-pick-switch-${role}`}
                          aria-label={`${t(($) => $.settings.tiers.auto_pick_label)} ${roleLabel(role)}`}
                          checked={autoPick}
                          onCheckedChange={(checked) =>
                            setRoleAutoPick((prev) => ({ ...prev, [role]: checked }))
                          }
                        />
                        <span className="text-caption text-muted-foreground">
                          {autoPick
                            ? t(($) => $.settings.tiers.auto_pick_badge)
                            : t(($) => $.settings.tiers.auto_pick_badge_manual)}
                        </span>
                        {/* M-888/M-1330: Auto (0) or an explicit 1..5 floor. */}
                        <select
                          data-testid={`tier-role-min-difficulty-${role}`}
                          aria-labelledby={`${settingId}-label`}
                          title={t(($) => $.settings.tiers.min_difficulty_hint)}
                          className="h-8 max-w-64 rounded-md border bg-background px-2 text-body"
                          value={roleMinDifficulty[role] ?? 0}
                          onChange={(event) =>
                            setRoleMinDifficulty((prev) => ({
                              ...prev,
                              [role]: Number(event.target.value),
                            }))
                          }
                        >
                          <option value={0}>
                            {t(($) => $.settings.tiers.min_difficulty_option_auto)}
                          </option>
                          <option value={1}>
                            {t(($) => $.settings.tiers.min_difficulty_option_1)}
                          </option>
                          <option value={2}>
                            {t(($) => $.settings.tiers.min_difficulty_option_2)}
                          </option>
                          <option value={3}>
                            {t(($) => $.settings.tiers.min_difficulty_option_3)}
                          </option>
                          <option value={4}>
                            {t(($) => $.settings.tiers.min_difficulty_option_4)}
                          </option>
                          <option value={5}>
                            {t(($) => $.settings.tiers.min_difficulty_option_5)}
                          </option>
                        </select>
                        {tier?.suggested_min_difficulty !== undefined &&
                          (roleMinDifficulty[role] ?? 0) !==
                            tier.suggested_min_difficulty && (
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              data-testid={`tier-role-apply-suggestion-${role}`}
                              title={t(($) => $.settings.tiers.recommended_badge_hint)}
                              onClick={() =>
                                setRoleMinDifficulty((prev) => ({
                                  ...prev,
                                  [role]: tier.suggested_min_difficulty!,
                                }))
                              }
                            >
                              {t(($) => $.settings.tiers.apply_suggestion_action)}
                            </Button>
                          )}
                      </div>
                    );
                  })}
                </div>
              )}
              <p className="text-caption text-muted-foreground">
                {t(($) => $.settings.tiers.auto_pick_hint)}
              </p>
              <p
                data-testid="tier-min-difficulty-hint"
                className="text-caption text-muted-foreground"
              >
                {t(($) => $.settings.tiers.min_difficulty_hint)}
              </p>
            </div>
          </div>

          {/* M-498: a multi-select whose ticks render as tags, instead of a
              row of seven checkboxes. Empty reads "None". */}
          <div className="space-y-1.5" data-testid="tier-quota-select">
            <Label>{t(($) => $.settings.tiers.quota_label)}</Label>
            <div className="flex flex-wrap items-center gap-1.5">
              {quotaKinds.length === 0 ? (
                <span
                  data-testid="tier-quota-none"
                  className="text-body text-muted-foreground"
                >
                  {t(($) => $.settings.tiers.quota_none)}
                </span>
              ) : (
                quotaKinds.map((kind) => (
                  <Badge
                    key={kind}
                    variant="secondary"
                    data-testid={`tier-quota-tag-${kind}`}
                    className="gap-1 pr-1"
                  >
                    {quotaLabel(kind)}
                    <button
                      type="button"
                      aria-label={t(($) => $.settings.tiers.quota_remove, {
                        name: quotaLabel(kind),
                      })}
                      className="rounded-sm p-0.5 hover:bg-surface-hover"
                      onClick={() => toggleQuota(kind, false)}
                    >
                      <X aria-hidden="true" className="size-3" />
                    </button>
                  </Badge>
                ))
              )}
              <Popover>
                <PopoverTrigger
                  render={
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      data-testid="tier-quota-add"
                      aria-label={t(($) => $.settings.tiers.quota_select)}
                    >
                      <Plus aria-hidden="true" className="size-3.5" />
                      {t(($) => $.settings.tiers.quota_add)}
                    </Button>
                  }
                />
                <PopoverContent align="start" className="w-60 p-1">
                  {quotaOptions.map((entry) => (
                    <label
                      key={entry.kind}
                      htmlFor={`tier-quota-${entry.kind}`}
                      className="flex items-center gap-2 rounded-sm px-2 py-1.5 text-body hover:bg-surface-hover"
                    >
                      <Checkbox
                        id={`tier-quota-${entry.kind}`}
                        checked={quotaKinds.includes(entry.kind)}
                        onCheckedChange={(checked) =>
                          toggleQuota(entry.kind, checked === true)
                        }
                      />
                      {entry.label}
                    </label>
                  ))}
                </PopoverContent>
              </Popover>
            </div>
            <p className="text-caption text-muted-foreground">
              {t(($) => $.settings.tiers.quota_helper)}
            </p>
          </div>

          <div className="grid gap-4 md:grid-cols-3">
            <div className="space-y-1.5">
              <Label htmlFor="tier-ctx">{t(($) => $.settings.tiers.ctx_label)}</Label>
              <Input
                id="tier-ctx"
                inputMode="numeric"
                value={ctxMax}
                onChange={(e) => setCtxMax(e.target.value)}
              />
              {fieldErrors.ctx && (
                <p className="text-caption text-destructive">
                  {fieldErrors.ctx}
                </p>
              )}
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="tier-compact">
                {t(($) => $.settings.tiers.compact_label)}
              </Label>
              <Input
                id="tier-compact"
                inputMode="numeric"
                value={compactPct}
                onChange={(e) => setCompactPct(e.target.value)}
              />
              {fieldErrors.compact && (
                <p className="text-caption text-destructive">
                  {fieldErrors.compact}
                </p>
              )}
              {compactTokens > 0 && (
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.settings.tiers.compact_tokens_hint, {
                    tokens: compactTokens.toLocaleString(),
                  })}
                </p>
              )}
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="tier-ceiling">
                {t(($) => $.settings.tiers.ceiling_label)}
              </Label>
              <Input
                id="tier-ceiling"
                inputMode="numeric"
                value={ceiling}
                onChange={(e) => setCeiling(e.target.value)}
                placeholder={t(($) => $.settings.tiers.ceiling_placeholder)}
              />
              {fieldErrors.ceiling && (
                <p className="text-caption text-destructive">
                  {fieldErrors.ceiling}
                </p>
              )}
              <p className="text-caption text-muted-foreground">
                {t(($) => $.settings.tiers.ceiling_hint)}
              </p>
            </div>
          </div>

          {/* M-800: per-tier CLI args merged after the agent's own custom_args
              at claim time (antigravity only). Clearing the field sends [] and
              restores the default launch. */}
          <div className="space-y-1.5">
            <Label htmlFor="tier-custom-args">
              {t(($) => $.settings.tiers.custom_args_label)}
            </Label>
            <Input
              id="tier-custom-args"
              value={customArgsText}
              onChange={(e) => setCustomArgsText(e.target.value)}
              placeholder={t(($) => $.settings.tiers.custom_args_placeholder)}
            />
            <p className="text-caption text-muted-foreground">
              {t(($) => $.settings.tiers.custom_args_hint)}
            </p>
          </div>

          <div className="space-y-2" data-testid="tier-members-editor">
            <div className="flex items-center justify-between gap-3">
              <div>
                <Label>{t(($) => $.settings.tiers.members_label)}</Label>
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.settings.tiers.members_helper)}
                </p>
              </div>
              <Button
                variant="outline"
                size="sm"
                onClick={() =>
                  setRows((prev) => [...(prev ?? []), blankDraftMember()])
                }
                disabled={rows === null}
              >
                {t(($) => $.settings.tiers.add_member)}
              </Button>
            </div>
            {rows === null ? (
              <p className="flex items-center gap-2 px-2 py-3 text-body text-muted-foreground">
                <Loader2 aria-hidden="true" className="size-4 animate-spin motion-reduce:animate-none" />
                {t(($) => $.settings.tiers.loading)}
              </p>
            ) : rows.length === 0 ? (
              <p className="rounded-md border border-dashed px-3 py-4 text-body text-muted-foreground">
                {t(($) => $.settings.tiers.members_empty)}
              </p>
            ) : (
              <ul className="space-y-2">
                {rows.map((row, index) => (
                  <MemberRowEditor
                    key={row.key}
                    row={row}
                    index={index}
                    total={rows.length}
                    runtimes={runtimes}
                    currentUserId={currentMember.userId}
                    workspaceMembers={workspaceMembers}
                    pending={pending}
                    error={fieldErrors[`member-${row.key}`]}
                    slotsError={fieldErrors[`member-slots-${row.key}`]}
                    resumeError={fieldErrors[`member-resume-${row.key}`]}
                    onChange={(patch) => updateRow(row.key, patch)}
                    onMove={(direction) => moveRow(index, direction)}
                    onRemove={() =>
                      setRows((prev) =>
                        (prev ?? []).filter((r) => r.key !== row.key),
                      )
                    }
                  />
                ))}
              </ul>
            )}
            {fieldErrors.members && (
              <p className="text-caption text-destructive">
                {fieldErrors.members}
              </p>
            )}
          </div>

          </fieldset>

          {error && <p className="text-body text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose} disabled={pending}>
            {t(($) => $.settings.tiers.cancel)}
          </Button>
          <Button
            onClick={() => void handleSave()}
            disabled={pending || rows === null}
          >
            {pending
              ? t(($) => $.settings.tiers.saving)
              : t(($) => $.settings.tiers.save_action)}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** One member line, using the same runtime, model and thinking pickers as agent settings. */
function MemberRowEditor({
  row,
  index,
  total,
  runtimes,
  currentUserId,
  workspaceMembers,
  pending,
  error,
  slotsError,
  resumeError,
  onChange,
  onMove,
  onRemove,
}: {
  row: DraftMember;
  index: number;
  total: number;
  runtimes: AgentRuntime[];
  currentUserId: string | null;
  workspaceMembers: MemberWithUser[];
  pending: boolean;
  error?: string;
  slotsError?: string;
  resumeError?: string;
  onChange: (patch: Partial<DraftMember>) => void;
  onMove: (direction: -1 | 1) => void;
  onRemove: () => void;
}) {
  const { t } = useT("moct");
  const queryClient = useQueryClient();
  const runtime = runtimes.find((item) => item.id === row.runtimeId) ?? null;
  const runtimeOnline = runtime?.status === "online";
  const modelsQuery = useQuery(
    runtimeModelsOptions(runtimeOnline ? runtime.id : null),
  );
  const catalog = modelsQuery.data?.supported ? modelsQuery.data.models : null;
  const thinkingLevels = thinkingLevelsForMember(
    catalog,
    row.model,
    runtime?.provider ?? row.provider,
  );
  // M-634: a stored model that the runtime's discovered catalog no longer
  // offers is displayed and saved unchanged, but the editor must say so.
  // Only an authoritative catalog may flag it: offline, discovery errors and
  // runtimes without per-model selection keep their stored value unflagged.
  const modelIsStale =
    catalog !== null &&
    catalog.length > 0 &&
    !modelsQuery.isLoading &&
    row.model.trim() !== "" &&
    !findModelCapabilityEntry(
      catalog,
      row.model.trim(),
      runtime?.provider ?? row.provider,
    );

  const changeRuntime = async (runtimeId: string) => {
    const nextRuntime = runtimes.find((item) => item.id === runtimeId);
    if (!nextRuntime) return;
    let nextCatalog = null;
    if (nextRuntime.status === "online") {
      try {
        const result = await queryClient.fetchQuery(
          runtimeModelsOptions(nextRuntime.id),
        );
        nextCatalog = result.supported ? result.models : null;
      } catch {
        // An unavailable catalog cannot safely invalidate stored values.
      }
    }
    const values = memberAfterRuntimeChange({
      model: row.model,
      thinkingLevel: row.thinkingLevel,
      provider: nextRuntime.provider,
      catalog: nextCatalog,
    });
    onChange({
      runtimeId,
      provider: nextRuntime.provider,
      ...values,
      requiresRuntime: true,
    });
  };

  const changeModel = (model: string) => {
    const values = memberAfterModelChange({
      model,
      thinkingLevel: row.thinkingLevel,
      provider: runtime?.provider ?? row.provider,
      catalog,
    });
    onChange({ ...values, requiresRuntime: true });
  };

  return (
    <li
      data-testid={`tier-member-row-${index}`}
      className="@container space-y-1 rounded-md border bg-surface-raised/40 px-2 py-2"
    >
      <div className="grid grid-cols-[minmax(0,1fr)_minmax(0,1fr)] items-start gap-2 @[46rem]:grid-cols-[1.25rem_minmax(0,1.15fr)_minmax(0,1.15fr)_minmax(0,1fr)_4.5rem_4.5rem_auto]">
        <span
          aria-hidden
          className="col-start-1 row-start-1 flex h-8 w-5 items-center text-caption text-muted-foreground"
          title={t(($) => $.settings.tiers.member_position, { position: index + 1 })}
        >
          {index + 1}
        </span>
        <div className="col-start-1 row-start-2 min-w-0 @[46rem]:col-start-2 @[46rem]:row-start-1">
          <RuntimePicker
            value={row.runtimeId}
            runtimes={runtimes}
            members={workspaceMembers}
            currentUserId={currentUserId}
            variant="field"
            onChange={changeRuntime}
          />
        </div>
        <div className="col-start-2 row-start-2 min-w-0 @[46rem]:col-start-3 @[46rem]:row-start-1">
          <ModelPicker
            runtimeId={runtime?.id ?? null}
            runtimeOnline={runtimeOnline}
            value={row.model}
            variant="field"
            onChange={changeModel}
          />
        </div>
        <div className="col-start-1 row-start-3 min-w-0 @[46rem]:col-start-4 @[46rem]:row-start-1">
          {thinkingLevels.length > 0 || row.thinkingLevel ? (
            <ThinkingPicker
              value={row.thinkingLevel}
              levels={thinkingLevels}
              variant="field"
              onChange={(thinkingLevel) =>
                onChange({ thinkingLevel, requiresRuntime: true })
              }
            />
          ) : null}
        </div>
        <div className="col-start-2 row-start-3 min-w-0 space-y-1 @[46rem]:col-start-5 @[46rem]:row-start-1">
          <Label htmlFor={`member-slots-${row.key}`} className="text-caption">
            {t(($) => $.settings.tiers.member_slots_label)}
          </Label>
          <Input
            id={`member-slots-${row.key}`}
            type="text"
            inputMode="numeric"
            pattern="[0-9]*"
            maxLength={3}
            className="max-w-24 text-center tabular-nums"
            value={row.providerSlots}
            onChange={(e) => onChange({ providerSlots: e.target.value })}
          />
        </div>
        <div className="col-start-2 row-start-4 min-w-0 space-y-1 @[46rem]:col-start-6 @[46rem]:row-start-1">
          <Label
            htmlFor={`member-resume-${row.key}`}
            className="text-caption"
            title={t(($) => $.settings.tiers.member_resume_hint)}
          >
            {t(($) => $.settings.tiers.member_resume_label)}
          </Label>
          <Input
            id={`member-resume-${row.key}`}
            type="text"
            inputMode="numeric"
            pattern="[0-9]*"
            maxLength={3}
            className="max-w-24 text-center tabular-nums"
            value={row.resumeConcurrency}
            onChange={(e) => onChange({ resumeConcurrency: e.target.value })}
          />
        </div>
        <div className="col-start-2 row-start-1 flex items-start justify-end gap-1 @[46rem]:col-start-7 @[46rem]:justify-start @[46rem]:pt-5">
          <Button
            variant="ghost"
            size="sm"
            disabled={index === 0 || pending}
            onClick={() => onMove(-1)}
            aria-label={t(($) => $.settings.tiers.member_move_up, {
              name: `${row.provider} ${row.model}`.trim(),
            })}
          >
            ↑
          </Button>
          <Button
            variant="ghost"
            size="sm"
            disabled={index === total - 1 || pending}
            onClick={() => onMove(1)}
            aria-label={t(($) => $.settings.tiers.member_move_down, {
              name: `${row.provider} ${row.model}`.trim(),
            })}
          >
            ↓
          </Button>
          <Button
            variant="ghost"
            size="sm"
            disabled={pending}
            onClick={onRemove}
            aria-label={t(($) => $.settings.tiers.remove_member)}
          >
            ×
          </Button>
        </div>
      </div>
      {modelIsStale && (
        <p
          className="text-caption text-destructive"
          data-testid={`tier-member-stale-model-${index}`}
          role="status"
        >
          {t(($) => $.settings.tiers.member_model_not_in_catalog, {
            model: row.model.trim(),
          })}
        </p>
      )}
      {error && <p className="text-caption text-destructive">{error}</p>}
      {slotsError && (
        <p className="text-caption text-destructive">{slotsError}</p>
      )}
      {resumeError && (
        <p className="text-caption text-destructive">{resumeError}</p>
      )}
    </li>
  );
}
